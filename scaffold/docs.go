package main

import (
	_ "embed"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
)

// guide is the scaffold's guide, README.md: shipped in the binary, so that
// `scaffold docs` in a project prints the guide of the version it pins.
//
//go:embed README.md
var guide string

// topicNames names each top-level section of the guide (its "## " heading)
// for `scaffold docs <topic>`. A test fails when a section has no name or a
// name no section, so the names stay stable as the guide changes.
var topicNames = map[string]string{
	"Start":                         "start",
	"Commands":                      "commands",
	"The shape":                     "shape",
	"The flow (always the same)":    "flow",
	"Where to put what":             "where",
	"Files: yours or generated":     "generated",
	"Data (PostgreSQL)":             "data",
	"Lists (pagination)":            "lists",
	"Authentication":                "auth",
	"Tenancy":                       "tenancy",
	"Outside services (gateways)":   "gateways",
	"Files (object storage)":        "storage",
	"Configuration":                 "config",
	"Processes: api and worker":     "processes",
	"Observability (OpenTelemetry)": "observability",
	"Errors and logging":            "errors",
	"API specs (OpenAPI)":           "openapi",
	"Tests":                         "tests",
	"Checking the rules":            "rules",
	"Not covered yet":               "gaps",
	"Developing the scaffold":       "develop",
}

// topicAliases are other names people reach for, mapped to the topic.
var topicAliases = map[string]string{
	"settings":    "config",
	"env":         "config",
	"layout":      "shape",
	"logging":     "errors",
	"sentry":      "errors",
	"spec":        "openapi",
	"specs":       "openapi",
	"schema":      "openapi",
	"jobs":        "data",
	"pagination":  "lists",
	"paging":      "lists",
	"postgres":    "data",
	"worker":      "processes",
	"archtest":    "rules",
	"upgrade":     "generated",
	"tickets":     "tenancy",
	"tenant-gate": "tenancy",
}

// docRef is how an error or a check names a topic to read.
func docRef(topic string) string {
	return "go tool scaffold docs " + topic
}

// section is one top-level section of the guide.
type section struct {
	name    string   // the topic name
	heading string   // the text after "## "
	subs    []string // the text after each "### " in it
	text    string   // the section, its heading included
}

// parsedGuide is the guide split into its preamble (before the first "## ")
// and its sections, and the topic each heading's anchor belongs to.
type parsedGuide struct {
	preamble string
	sections []section
	anchors  map[string]string // GitHub anchor -> topic name
}

// parseGuide splits text at its "## " headings, outside fenced code.
func parseGuide(text string) (parsedGuide, error) {
	g := parsedGuide{anchors: map[string]string{}}
	var cur *section
	var b strings.Builder
	flush := func() {
		if cur == nil {
			g.preamble = b.String()
		} else {
			cur.text = b.String()
			g.sections = append(g.sections, *cur)
		}
		b.Reset()
	}
	fenced := false
	for _, line := range strings.SplitAfter(text, "\n") {
		trimmed := strings.TrimRight(line, "\n")
		if strings.HasPrefix(trimmed, "```") {
			fenced = !fenced
		}
		switch {
		case !fenced && strings.HasPrefix(trimmed, "## "):
			flush()
			heading := strings.TrimPrefix(trimmed, "## ")
			name, ok := topicNames[heading]
			if !ok {
				return g, fmt.Errorf("the guide's section %q has no topic name", heading)
			}
			cur = &section{name: name, heading: heading}
			g.anchors[anchor(heading)] = name
		case !fenced && strings.HasPrefix(trimmed, "### ") && cur != nil:
			heading := strings.TrimPrefix(trimmed, "### ")
			cur.subs = append(cur.subs, heading)
			g.anchors[anchor(heading)] = cur.name
		}
		b.WriteString(line)
	}
	flush()
	return g, nil
}

// anchor is the anchor GitHub gives a heading: lower case, punctuation
// dropped, spaces as hyphens.
func anchor(heading string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(heading) {
		switch {
		case r == ' ':
			b.WriteRune('-')
		case r == '-' || r == '_' || ('a' <= r && r <= 'z') || ('0' <= r && r <= '9'):
			b.WriteRune(r)
		}
	}
	return b.String()
}

var anchorLink = regexp.MustCompile(`\[([^\]]+)\]\(#([a-z0-9_-]+)\)`)

// render rewrites the guide's links to its own headings, which a terminal
// cannot follow, into the command printing their topic.
func (g parsedGuide) render(text string) (string, error) {
	var missing []string
	out := anchorLink.ReplaceAllStringFunc(text, func(m string) string {
		sub := anchorLink.FindStringSubmatch(m)
		topic, ok := g.anchors[sub[2]]
		if !ok {
			missing = append(missing, sub[2])
			return m
		}
		return fmt.Sprintf("%s (`%s`)", sub[1], docRef(topic))
	})
	if len(missing) > 0 {
		return "", fmt.Errorf("the guide links to headings it does not have: %s", strings.Join(missing, ", "))
	}
	return out, nil
}

// docs prints the guide: with no argument its introduction and the list of
// topics, with "all" the whole guide, with a topic name that section.
func docs(w io.Writer, args []string) error {
	if len(args) > 1 {
		return fmt.Errorf("docs takes at most one topic\n\n%s", usage)
	}
	g, err := parseGuide(guide)
	if err != nil {
		return err
	}
	var text string
	switch {
	case len(args) == 0:
		var b strings.Builder
		b.WriteString(g.preamble)
		b.WriteString("## Topics\n\n")
		for _, s := range g.sections {
			fmt.Fprintf(&b, "  %-14s %s", s.name, s.heading)
			if len(s.subs) > 0 {
				fmt.Fprintf(&b, " (%s)", strings.Join(s.subs, "; "))
			}
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "\n`%s` prints one topic, `%s` the whole guide.\n", docRef("<topic>"), docRef("all"))
		text = b.String()
	case args[0] == "all":
		text = guide
	default:
		if t, ok := topicAliases[args[0]]; ok {
			args = []string{t}
		}
		var names []string
		for _, s := range g.sections {
			if s.name == args[0] {
				text = s.text
			}
			names = append(names, s.name)
		}
		if text == "" {
			return fmt.Errorf("no topic %q: the topics are %s, or all", args[0], strings.Join(names, ", "))
		}
	}
	out, err := g.render(text)
	if err != nil {
		return err
	}
	_, err = io.WriteString(w, out)
	return err
}

// docsError is an error that names the guide's topic explaining what it
// refuses, so that whoever meets it, often an agent, reads the rule before
// working around it.
type docsError struct {
	topic string
	err   error
}

func (e docsError) Error() string { return e.err.Error() + "\n  see: " + docRef(e.topic) }
func (e docsError) Unwrap() error { return e.err }

// seeDocs names topic in err, unless err is nil or names a topic already.
func seeDocs(topic string, err error) error {
	var named docsError
	if err == nil || errors.As(err, &named) {
		return err
	}
	return docsError{topic: topic, err: err}
}
