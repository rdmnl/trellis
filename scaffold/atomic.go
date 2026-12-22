package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// A command that fails leaves the project as it found it: half of a
// command's files (a port with no adapter, a capability's directory with no
// module in go.mod) would have every later command refused, for what the
// developer never wrote. It takes back what it wrote and nothing else: the
// developer may save files while it runs, and those stay. So a command
// writes the project's files through the methods below, which record them.

// fileState is a file at one moment: its content, or that it was not there.
type fileState struct {
	exists bool
	data   []byte
	mode   fs.FileMode
}

func (s fileState) equal(o fileState) bool {
	return s.exists == o.exists && bytes.Equal(s.data, o.data)
}

func readState(name string) (fileState, error) {
	info, err := os.Stat(name)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) { // or a parent is a file
		return fileState{}, nil
	}
	if err != nil {
		return fileState{}, err
	}
	data, err := os.ReadFile(name)
	if err != nil {
		return fileState{}, err
	}
	return fileState{exists: true, data: data, mode: info.Mode().Perm()}, nil
}

// writtenFile is a file the command wrote or removed.
type writtenFile struct {
	was    fileState // before the command's first write, or as the developer saved it since
	left   fileState // as the command's last write left it
	edited bool      // the developer saved it between two of the command's writes
}

// journal is what a command wrote. A nil journal records nothing.
type journal struct {
	files map[string]*writtenFile
	dirs  []string // the directories it made, parents first
}

// before records name as it is, for a write that follows.
func (j *journal) before(name string) error {
	if j == nil {
		return nil
	}
	now, err := readState(name)
	if err != nil {
		return err
	}
	w := j.files[name]
	switch {
	case w == nil:
		j.files[name] = &writtenFile{was: now, left: now}
	case !now.equal(w.left):
		w.edited = w.edited || !w.left.equal(w.was)
		w.was, w.left = now, now
	}
	return nil
}

// after records name as the command's write left it, whether or not the
// write failed.
func (j *journal) after(name string) error {
	if j == nil {
		return nil
	}
	now, err := readState(name)
	if err != nil {
		return err
	}
	j.files[name].left = now
	return nil
}

// restore takes back what the command wrote. It returns the files it wrote
// that the developer saved since, which stay as they were saved.
func (j *journal) restore() (kept []string, err error) {
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(j.files)) {
		w := j.files[name]
		now, err := readState(name)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		saved := !now.equal(w.left)
		if w.edited || saved && !w.left.equal(w.was) {
			kept = append(kept, name)
		}
		switch {
		case saved || now.equal(w.was):
		case !w.was.exists:
			// Through a link that led nowhere, the write made its target.
			target, err := filepath.EvalSymlinks(name)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			errs = append(errs, os.Remove(target))
		default:
			errs = append(errs, os.MkdirAll(filepath.Dir(name), 0o755), os.WriteFile(name, w.was.data, w.was.mode))
		}
	}
	for _, dir := range slices.Backward(j.dirs) {
		entries, err := os.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || len(entries) > 0 {
			continue // it holds a file the developer saved
		}
		errs = append(errs, err, os.Remove(dir))
	}
	return kept, errors.Join(errs...)
}

// writeFile writes a file of the project, in a directory that exists.
func (p *project) writeFile(name string, data []byte) error {
	if err := p.journal.before(name); err != nil {
		return err
	}
	err := os.WriteFile(name, data, 0o644)
	return errors.Join(err, p.journal.after(name))
}

// removeAll removes a file or directory of the project, if it exists.
func (p *project) removeAll(name string) error {
	var files []string
	err := filepath.WalkDir(name, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		files = append(files, path)
		return p.journal.before(path)
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	errs := []error{os.RemoveAll(name)}
	for _, f := range files {
		errs = append(errs, p.journal.after(f))
	}
	return errors.Join(errs...)
}

// mkdirAll makes a directory of the project, and its parents.
func (p *project) mkdirAll(dir string) error {
	if p.journal != nil {
		var missing []string
		for d := dir; !exists(d); d = filepath.Dir(d) {
			missing = append(missing, d)
		}
		slices.Reverse(missing)
		p.journal.dirs = append(p.journal.dirs, missing...)
	}
	return os.MkdirAll(dir, 0o755)
}

// goFiles are the files the go command writes, in the project's modules.
func (p *project) goFiles() []string {
	return []string{
		p.file("go.mod"), p.file("go.sum"),
		p.file("tools", "sqlc", "go.mod"), p.file("tools", "sqlc", "go.sum"),
	}
}

// atomically runs a command that changes the project; when it fails, is
// interrupted (its go commands stopped) or panics, what it wrote is taken
// back.
func (p *project) atomically(command func() error) error {
	j := &journal{files: map[string]*writtenFile{}}
	p.journal = j
	defer func() {
		p.journal = nil
		if r := recover(); r != nil {
			p.changes = nil
			if _, err := j.restore(); err != nil {
				fmt.Fprintln(os.Stderr, "scaffold: the project could not be put back as it was before the command:", err)
			}
			panic(r)
		}
	}()
	cause := command()
	if cause == nil {
		return nil
	}
	if interrupt.Err() != nil {
		cause = fmt.Errorf("interrupted; what the command wrote is taken back: %w", cause)
	}
	p.changes = nil
	kept, err := j.restore()
	if err != nil {
		cause = errors.Join(cause, fmt.Errorf("the project could not be put back as it was before the command: %w", err))
	}
	if len(kept) > 0 {
		for i, name := range kept {
			kept[i] = p.rel(name)
		}
		cause = errors.Join(cause, fmt.Errorf("saved while the command ran, so left as saved, with what the command had written there: %s", strings.Join(kept, ", ")))
	}
	return cause
}
