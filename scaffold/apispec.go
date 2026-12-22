package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/format"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v4"
)

// specName is what an API spec's file may be named, without .yaml.
var specName = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)

// apispecSource is the Go source of internal/wire/apispec: every spec of
// dir, api/openapi, in JSON, for the service to embed.
func apispecSource(dir string) ([]byte, error) {
	entries, err := os.ReadDir(dir) // sorted
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	var files []string
	for _, e := range entries {
		switch f := filepath.Join(dir, e.Name()); filepath.Ext(f) {
		case ".yml":
			return nil, fmt.Errorf("%s: name an API spec <name>.yaml", f)
		case ".yaml":
			files = append(files, f)
		}
	}
	var b bytes.Buffer
	b.WriteString(`// Package apispec holds the service's API specs, the OpenAPI documents of
// api/openapi, in JSON: what openapi.Load checks request bodies against, and
// archtest the modules' routes. It is written from the YAML: edit that, then
// run go tool scaffold sync.
package apispec

// Specs returns every spec of api/openapi, in JSON, by its file's name
// without .yaml.
func Specs() map[string]string {
	return map[string]string{
`)
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".yaml")
		if !specName.MatchString(name) {
			return nil, fmt.Errorf("%s: name an API spec in lower-case letters, digits, _ and -", f)
		}
		src, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		js, err := specJSON(src)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		fmt.Fprintf(&b, "%q: `%s`,\n", name, js)
	}
	b.WriteString("}\n}\n")
	src, err := format.Source(b.Bytes())
	if err != nil {
		return nil, fmt.Errorf("apispec: %w", err)
	}
	return src, nil
}

// specJSON turns a YAML document into indented JSON, which a Go raw string
// holds: a backtick, only ever in a JSON string, is written as its JSON
// escape, backslash u0060.
func specJSON(src []byte) ([]byte, error) {
	var n yaml.Node
	if err := yaml.Unmarshal(src, &n); err != nil {
		return nil, err
	}
	if n.Kind == 0 {
		return nil, fmt.Errorf("the file is empty")
	}
	v, err := fromYAML(&n)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.ReplaceAll(bytes.TrimSpace(b.Bytes()), []byte("`"), []byte("\\u0060")), nil
}

// fromYAML is the JSON value of a YAML node: a mapping's keys are their
// text (a response's 200 is "200"), and a date is the text it is written
// as.
func fromYAML(n *yaml.Node) (any, error) {
	switch n.Kind {
	case yaml.DocumentNode:
		if len(n.Content) == 0 {
			return nil, nil
		}
		return fromYAML(n.Content[0])
	case yaml.AliasNode:
		return fromYAML(n.Alias)
	case yaml.MappingNode:
		m := make(map[string]any, len(n.Content)/2)
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Kind != yaml.ScalarNode {
				return nil, fmt.Errorf("line %d: a key that is not text, which JSON cannot hold", k.Line)
			}
			if k.Tag == "!!merge" {
				return nil, fmt.Errorf("line %d: a merge key (<<), which OpenAPI does not have: use a $ref", k.Line)
			}
			v, err := fromYAML(n.Content[i+1])
			if err != nil {
				return nil, err
			}
			m[k.Value] = v
		}
		return m, nil
	case yaml.SequenceNode:
		list := make([]any, 0, len(n.Content))
		for _, c := range n.Content {
			v, err := fromYAML(c)
			if err != nil {
				return nil, err
			}
			list = append(list, v)
		}
		return list, nil
	case yaml.ScalarNode:
		switch n.Tag {
		case "!!str", "!!timestamp", "!!binary":
			return n.Value, nil
		}
		var v any
		if err := n.Decode(&v); err != nil {
			return nil, fmt.Errorf("line %d: %w", n.Line, err)
		}
		if f, ok := v.(float64); ok && (math.IsInf(f, 0) || math.IsNaN(f)) {
			return nil, fmt.Errorf("line %d: %s, which JSON cannot hold", n.Line, n.Value)
		}
		return v, nil
	}
	return nil, fmt.Errorf("line %d: a YAML node JSON cannot hold", n.Line)
}
