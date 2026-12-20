package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// A command that fails leaves the project as it found it: half of a
// command's files (a port with no adapter, a capability's directory with no
// module in go.mod) would have every later command refused, for what the
// developer never wrote.

// savedFile is a file as it was before a command.
type savedFile struct {
	data []byte
	mode fs.FileMode
}

// savedTree is what a command may write: the files at the project's root
// and those of its directories, as they were.
type savedTree struct {
	root  string
	files map[string]savedFile
	dirs  map[string]bool
}

// savedDirs are the directories commands write in; the files beside them, at
// the project's root, are saved too.
var savedDirs = []string{"internal", "cmd", "api", "tools", "docs", ".devcontainer"}

// saveTree reads what a command may write of the project at root.
func saveTree(root string) (*savedTree, error) {
	t := &savedTree{root: root, files: map[string]savedFile{}, dirs: map[string]bool{}}
	err := t.walk(func(path string, d fs.DirEntry) error {
		if d.IsDir() {
			t.dirs[path] = true
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		t.files[path] = savedFile{data: data, mode: info.Mode().Perm()}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the project before changing it: %w", err)
	}
	return t, nil
}

// walk calls f for each directory and regular file a command may write.
func (t *savedTree) walk(f func(path string, d fs.DirEntry) error) error {
	entries, err := os.ReadDir(t.root)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.Type().IsRegular() && !strings.HasPrefix(e.Name(), ".env") {
			if err := f(filepath.Join(t.root, e.Name()), e); err != nil {
				return err
			}
		}
	}
	for _, dir := range savedDirs {
		err := filepath.WalkDir(filepath.Join(t.root, dir), func(path string, d fs.DirEntry, err error) error {
			switch {
			case errors.Is(err, fs.ErrNotExist):
				return nil
			case err != nil:
				return err
			case d.IsDir() && d.Name() == "node_modules":
				return fs.SkipDir
			case !d.IsDir() && !d.Type().IsRegular():
				return nil
			}
			return f(path, d)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// restore puts the project back as it was: a file that changed gets its
// content back, one that is new is removed, and so is a new directory.
func (t *savedTree) restore() error {
	var dirs []string // the new ones, parents first
	seen := map[string]bool{}
	err := t.walk(func(path string, d fs.DirEntry) error {
		if d.IsDir() {
			if !t.dirs[path] {
				dirs = append(dirs, path)
			}
			return nil
		}
		was, ok := t.files[path]
		if !ok {
			return os.Remove(path)
		}
		seen[path] = true
		now, err := os.ReadFile(path)
		if err != nil || bytes.Equal(now, was.data) {
			return err
		}
		return os.WriteFile(path, was.data, was.mode)
	})
	errs := []error{err}
	for i := len(dirs) - 1; i >= 0; i-- {
		errs = append(errs, os.Remove(dirs[i]))
	}
	for path, was := range t.files {
		if seen[path] {
			continue
		}
		errs = append(errs, os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, was.data, was.mode))
	}
	return errors.Join(errs...)
}

// atomically runs a command that changes the project; when it fails, is
// interrupted (its go commands stopped) or panics, the project is put back
// as it was before.
func (p *project) atomically(command func() error) error {
	before, err := saveTree(p.root)
	if err != nil {
		return err
	}
	defer func() {
		if r := recover(); r != nil {
			p.changes = nil
			if err := before.restore(); err != nil {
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
		cause = fmt.Errorf("interrupted; the project is as it was before the command: %w", cause)
	}
	p.changes = nil
	if err := before.restore(); err != nil {
		return errors.Join(cause, fmt.Errorf("the project could not be put back as it was before the command: %w", err))
	}
	return cause
}
