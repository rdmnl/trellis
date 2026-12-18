// Package openapi checks request bodies against the service's API specs:
// the OpenAPI 3.1 documents of api/openapi, which scaffold sync embeds as
// JSON (internal/wire/apispec). httpjson.Decode asks it, as an
// httpjson.Schemas, about a body sent to the route the request matched, so
// a handler reads only a body its operation's schema takes; what is wrong
// is a problem.Fields, one field per problem, each with a JSON Pointer, a
// code and a detail.
//
// The schemas are JSON Schema 2020-12, as OpenAPI 3.1 has them: their
// $refs point inside their own document, and a pattern is a Go regular
// expression (RE2), which has no lookaround.
package openapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/problem"
)

// API is the service's API specs, ready to check request bodies.
type API struct {
	bodies map[string]*jsonschema.Schema // by route: "POST /orders/{id}"
}

// Load compiles the JSON request-body schema of every operation of specs,
// OpenAPI documents in JSON by name.
func Load(specs map[string]string) (*API, error) {
	a := &API{bodies: map[string]*jsonschema.Schema{}}
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	c.AssertFormat()
	c.UseLoader(noLoader{})
	for _, name := range slices.Sorted(maps.Keys(specs)) {
		doc, err := jsonschema.UnmarshalJSON(strings.NewReader(specs[name]))
		if err != nil {
			return nil, fmt.Errorf("openapi: %s: %w", name, err)
		}
		bodies, err := Bodies(doc)
		if err != nil {
			return nil, fmt.Errorf("openapi: %s: %w", name, err)
		}
		loc := "file:///api/openapi/" + name + ".json"
		if err := c.AddResource(loc, doc); err != nil {
			return nil, fmt.Errorf("openapi: %s: %w", name, err)
		}
		for _, b := range bodies {
			if _, dup := a.bodies[b.Route]; dup {
				return nil, fmt.Errorf("openapi: %s: %s is an operation of another spec too", name, b.Route)
			}
			s, err := c.Compile(loc + "#" + b.Pointer)
			if err != nil {
				return nil, fmt.Errorf("openapi: %s: the request body of %s: %w", name, b.Route, err)
			}
			a.bodies[b.Route] = s
		}
	}
	return a, nil
}

// An Operation is one operation of a spec.
type Operation struct {
	Spec  string // the spec's name: its file's, in api/openapi, without .yaml
	Route string // "POST /orders/{id}"
	ID    string // its operationId
}

// Operations lists the operations of specs, OpenAPI documents in JSON by
// name, in order.
func Operations(specs map[string]string) ([]Operation, error) {
	var out []Operation
	for _, name := range slices.Sorted(maps.Keys(specs)) {
		var doc map[string]any
		if err := json.Unmarshal([]byte(specs[name]), &doc); err != nil {
			return nil, fmt.Errorf("openapi: %s: %w", name, err)
		}
		paths, _ := doc["paths"].(map[string]any)
		for _, path := range slices.Sorted(maps.Keys(paths)) {
			item, _ := paths[path].(map[string]any)
			for _, method := range slices.Sorted(maps.Keys(item)) {
				if !IsMethod(method) {
					continue
				}
				op, _ := item[method].(map[string]any)
				id, _ := op["operationId"].(string)
				out = append(out, Operation{Spec: name, Route: strings.ToUpper(method) + " " + path, ID: id})
			}
		}
	}
	return out, nil
}

// Check returns what in specs breaks the service's conventions, each error
// naming the spec. A spec is OpenAPI 3.1 or 3.2. Its paths are the routes'
// full paths: a server URL adds no path. Every operation has an
// operationId, unique among every spec's, and a default response that is a
// problem (application/problem+json); no two specs have the same
// operation. And Load takes the specs: every body schema compiles.
func Check(specs map[string]string) []error {
	var errs []error
	ids := map[string]string{}    // operationId: its spec and route
	routes := map[string]string{} // route: its spec
	for _, name := range slices.Sorted(maps.Keys(specs)) {
		fail := func(format string, args ...any) {
			errs = append(errs, fmt.Errorf("api/openapi/%s.yaml: %s", name, fmt.Sprintf(format, args...)))
		}
		var doc map[string]any
		if err := json.Unmarshal([]byte(specs[name]), &doc); err != nil {
			fail("%v", err)
			continue
		}
		if v, _ := doc["openapi"].(string); !strings.HasPrefix(v, "3.1.") && !strings.HasPrefix(v, "3.2.") {
			fail("openapi is %q: the service reads OpenAPI 3.1 and 3.2, whose schemas are JSON Schema 2020-12", v)
		}
		servers, _ := doc["servers"].([]any)
		for _, s := range servers {
			raw, _ := s.(map[string]any)["url"].(string)
			if u, err := url.Parse(raw); err != nil || strings.Trim(u.Path, "/") != "" {
				fail("server %q adds a path: the paths are the routes' full paths, so a server URL names a host alone", raw)
			}
		}
		paths, _ := doc["paths"].(map[string]any)
		for _, path := range slices.Sorted(maps.Keys(paths)) {
			item, _ := paths[path].(map[string]any)
			if !strings.HasPrefix(path, "/") {
				fail("path %q does not start with /", path)
			}
			for _, key := range slices.Sorted(maps.Keys(item)) {
				switch key {
				case "$ref", "query", "additionalOperations":
					fail("path %s: %s is not supported: write each operation under its method", path, key)
				}
				if !IsMethod(key) {
					continue
				}
				route := strings.ToUpper(key) + " " + path
				if other, dup := routes[route]; dup {
					fail("%s is an operation of api/openapi/%s.yaml too", route, other)
				}
				routes[route] = name
				op, _ := item[key].(map[string]any)
				id, _ := op["operationId"].(string)
				switch other, dup := ids[id]; {
				case id == "":
					fail("%s has no operationId", route)
				case dup:
					fail("%s: operationId %s is %s's too", route, id, other)
				default:
					ids[id] = name + " " + route
				}
				if !problemDefault(doc, op) {
					fail("%s: its default response is not a problem: give it application/problem+json content (the Problem response)", route)
				}
				if v, marked := op[ReadOnlyMark]; marked {
					switch {
					case v != "allowed":
						fail("%s: %s is %v: the one value is allowed", route, ReadOnlyMark, v)
					case safeMethod(key):
						fail("%s: %s marks a request that writes; a %s is never refused", route, ReadOnlyMark, strings.ToUpper(key))
					}
				}
			}
		}
	}
	if len(errs) == 0 {
		if _, err := Load(specs); err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

// ReadOnlyMark is the extension of an operation that stays open while its
// tenant is read-only (scaffold tenant-gate): "x-tenant-read-only: allowed"
// on cancelling, paying, exporting, deleting.
const ReadOnlyMark = "x-tenant-read-only"

// OpenWhenReadOnly returns whether the route a ServeMux pattern serves is
// an operation of specs marked with ReadOnlyMark.
func OpenWhenReadOnly(specs map[string]string) (func(pattern string) bool, error) {
	open := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(specs)) {
		var doc map[string]any
		if err := json.Unmarshal([]byte(specs[name]), &doc); err != nil {
			return nil, fmt.Errorf("openapi: %s: %w", name, err)
		}
		paths, _ := doc["paths"].(map[string]any)
		for path, item := range paths {
			ops, _ := item.(map[string]any)
			for method, op := range ops {
				if o, _ := op.(map[string]any); IsMethod(method) && o[ReadOnlyMark] == "allowed" {
					open[strings.ToUpper(method)+" "+path] = true
				}
			}
		}
	}
	return func(pattern string) bool { return open[Route(pattern)] }, nil
}

// safeMethod reports whether an operation's method, as a spec spells it,
// reads only.
func safeMethod(method string) bool {
	return method == "get" || method == "head" || method == "options"
}

// problemDefault reports whether op's default response, followed through
// a $ref, has application/problem+json content.
func problemDefault(doc any, op map[string]any) bool {
	responses, _ := op["responses"].(map[string]any)
	resp, _ := responses["default"].(map[string]any)
	if ref, ok := resp["$ref"].(string); ok {
		target, err := Resolve(doc, ref)
		if err != nil {
			return false
		}
		resp, _ = target.(map[string]any)
	}
	content, _ := resp["content"].(map[string]any)
	_, ok := content["application/problem+json"]
	return ok
}

// noLoader refuses every $ref outside the spec's own document.
type noLoader struct{}

func (noLoader) Load(url string) (any, error) {
	return nil, fmt.Errorf("%s: a $ref points outside its spec, which this service does not follow", url)
}

// A Body is where, in an OpenAPI document, the JSON schema of an
// operation's request body is.
type Body struct {
	Route   string // the operation: "POST /orders/{id}"
	Pointer string // the JSON Pointer of its schema in the document
}

// Bodies lists the operations of doc, an OpenAPI document as
// encoding/json or jsonschema.UnmarshalJSON decodes it, whose request body
// has a JSON media type with a schema, and where the schema is. A request
// body that is a $ref is followed, inside doc.
func Bodies(doc any) ([]Body, error) {
	root, _ := doc.(map[string]any)
	paths, _ := root["paths"].(map[string]any)
	var out []Body
	for _, path := range slices.Sorted(maps.Keys(paths)) {
		item, _ := paths[path].(map[string]any)
		for _, method := range slices.Sorted(maps.Keys(item)) {
			if !IsMethod(method) {
				continue
			}
			op, _ := item[method].(map[string]any)
			rb, ok := op["requestBody"].(map[string]any)
			if !ok {
				continue
			}
			ptr := "/paths/" + escape(path) + "/" + method + "/requestBody"
			if ref, ok := rb["$ref"].(string); ok {
				target, err := Resolve(doc, ref)
				if err != nil {
					return nil, fmt.Errorf("%s %s: %w", strings.ToUpper(method), path, err)
				}
				rb, _ = target.(map[string]any)
				ptr = strings.TrimPrefix(ref, "#")
			}
			content, _ := rb["content"].(map[string]any)
			mt := jsonMediaType(content)
			if mt == "" {
				continue
			}
			if m, _ := content[mt].(map[string]any); m["schema"] == nil {
				continue
			}
			out = append(out, Body{Route: strings.ToUpper(method) + " " + path, Pointer: ptr + "/content/" + escape(mt) + "/schema"})
		}
	}
	return out, nil
}

// IsMethod reports whether key, of an OpenAPI path item, is an operation's
// HTTP method.
func IsMethod(key string) bool {
	switch key {
	case "get", "put", "post", "delete", "options", "head", "patch", "trace":
		return true
	}
	return false
}

// Resolve returns what ref, a $ref inside doc ("#/components/..."), points
// to.
func Resolve(doc any, ref string) (any, error) {
	frag, ok := strings.CutPrefix(ref, "#")
	if !ok {
		return nil, fmt.Errorf("$ref %q points outside its spec, which this service does not follow", ref)
	}
	frag, err := url.PathUnescape(frag)
	if err != nil {
		return nil, fmt.Errorf("$ref %q: %w", ref, err)
	}
	if frag == "" {
		return doc, nil
	}
	v := doc
	for tok := range strings.SplitSeq(strings.TrimPrefix(frag, "/"), "/") {
		m, _ := v.(map[string]any)
		next, ok := m[strings.ReplaceAll(strings.ReplaceAll(tok, "~1", "/"), "~0", "~")]
		if !ok {
			return nil, fmt.Errorf("$ref %q points to nothing", ref)
		}
		v = next
	}
	return v, nil
}

// jsonMediaType is the JSON media type of an operation's request body
// content: application/json, else another JSON one (application/merge-patch+json);
// "" when it has none.
func jsonMediaType(content map[string]any) string {
	if _, ok := content["application/json"]; ok {
		return "application/json"
	}
	for _, mt := range slices.Sorted(maps.Keys(content)) {
		base, _, _ := strings.Cut(mt, ";")
		if base = strings.TrimSpace(base); strings.HasSuffix(base, "+json") || base == "application/json" {
			return mt
		}
	}
	return ""
}

// Route is the operation a ServeMux pattern serves, as Bodies names it: the
// method and the path, a wildcard's ... and {$} left out ("GET /files/{path...}"
// serves "GET /files/{path}"); "" for a pattern with no method or a host.
func Route(pattern string) string {
	f := strings.Fields(pattern)
	if len(f) != 2 || !strings.HasPrefix(f[1], "/") {
		return ""
	}
	path := strings.ReplaceAll(strings.ReplaceAll(f[1], "{$}", ""), "...}", "}")
	return f[0] + " " + path
}

// CheckBody returns a problem.Fields naming what is wrong with body, a
// request body sent to the route ServeMux pattern matched; nil when it
// passes, when the route's operation has no JSON body schema, and when it
// is not JSON at all (httpjson.Decode answers that).
func (a *API) CheckBody(pattern string, body []byte) error {
	s := a.bodies[Route(pattern)]
	if s == nil {
		return nil
	}
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(body))
	if err != nil {
		return nil
	}
	err = s.Validate(v)
	if err == nil {
		return nil
	}
	ve, ok := errors.AsType[*jsonschema.ValidationError](err)
	if !ok {
		return err
	}
	return problem.Fields(fields(ve)...)
}

// fields turns what the schema found wrong into one field per problem,
// each at its JSON Pointer. A detail is written from the schema (its
// bounds, values and formats), never from the request's values.
func fields(top *jsonschema.ValidationError) []problem.Field {
	var out []problem.Field
	add := func(ptr string, code problem.Code, detail string) {
		out = append(out, problem.Field{Pointer: ptr, Code: code, Detail: detail})
	}
	var walk func(e *jsonschema.ValidationError)
	walk = func(e *jsonschema.ValidationError) {
		at := pointer(e.InstanceLocation)
		switch k := e.ErrorKind.(type) {
		case *kind.Schema, *kind.Group, *kind.Reference, *kind.AllOf:
			if len(e.Causes) == 0 {
				add(at, problem.CodeInvalidValue, "")
			}
			for _, c := range e.Causes {
				walk(c)
			}
		case *kind.Required:
			for _, name := range k.Missing {
				add(at+"/"+escape(name), problem.CodeRequired, "is required")
			}
		case *kind.DependentRequired:
			for _, name := range k.Missing {
				add(at+"/"+escape(name), problem.CodeRequired, "is required with "+k.Prop)
			}
		case *kind.Dependency:
			for _, name := range k.Missing {
				add(at+"/"+escape(name), problem.CodeRequired, "is required with "+k.Prop)
			}
		case *kind.AdditionalProperties:
			for _, name := range k.Properties {
				add(at+"/"+escape(name), problem.CodeUnknownField, "is not a field of this body")
			}
		case *kind.PropertyNames:
			add(at+"/"+escape(k.Property), problem.CodeInvalidFormat, "is not an allowed field name")
		case *kind.Type:
			add(at, problem.CodeInvalidType, "must be of type "+strings.Join(k.Want, " or "))
		case *kind.MinLength:
			add(at, problem.CodeTooShort, fmt.Sprintf("must be at least %d characters", k.Want))
		case *kind.MaxLength:
			add(at, problem.CodeTooLong, fmt.Sprintf("must be at most %d characters", k.Want))
		case *kind.MinItems:
			add(at, problem.CodeTooShort, fmt.Sprintf("must have at least %d items", k.Want))
		case *kind.MaxItems:
			add(at, problem.CodeTooLong, fmt.Sprintf("must have at most %d items", k.Want))
		case *kind.MinProperties:
			add(at, problem.CodeTooShort, fmt.Sprintf("must have at least %d fields", k.Want))
		case *kind.MaxProperties:
			add(at, problem.CodeTooLong, fmt.Sprintf("must have at most %d fields", k.Want))
		case *kind.Minimum:
			add(at, problem.CodeTooSmall, "must be at least "+number(k.Want))
		case *kind.ExclusiveMinimum:
			add(at, problem.CodeTooSmall, "must be more than "+number(k.Want))
		case *kind.Maximum:
			add(at, problem.CodeTooLarge, "must be at most "+number(k.Want))
		case *kind.ExclusiveMaximum:
			add(at, problem.CodeTooLarge, "must be less than "+number(k.Want))
		case *kind.MultipleOf:
			add(at, problem.CodeInvalidValue, "must be a multiple of "+number(k.Want))
		case *kind.Enum:
			add(at, problem.CodeInvalidValue, "must be one of "+values(k.Want...))
		case *kind.Const:
			add(at, problem.CodeInvalidValue, "must be "+values(k.Want))
		case *kind.Pattern:
			add(at, problem.CodeInvalidFormat, "must match "+k.Want)
		case *kind.Format:
			add(at, problem.CodeInvalidFormat, "must be a valid "+k.Want)
		case *kind.UniqueItems:
			add(at, problem.CodeInvalidValue, "must not repeat an item")
		case *kind.AnyOf:
			add(at, problem.CodeInvalidValue, "matches none of the forms it may take")
		case *kind.OneOf:
			if len(k.Subschemas) > 1 {
				add(at, problem.CodeInvalidValue, "matches more than one of the forms it may take")
			} else {
				add(at, problem.CodeInvalidValue, "matches none of the forms it may take")
			}
		case *kind.Not, *kind.FalseSchema:
			add(at, problem.CodeInvalidValue, "is not allowed")
		default:
			add(at, problem.CodeInvalidValue, "")
		}
	}
	walk(top)
	slices.SortFunc(out, func(a, b problem.Field) int {
		return strings.Compare(a.Pointer+"\x00"+string(a.Code)+"\x00"+a.Detail, b.Pointer+"\x00"+string(b.Code)+"\x00"+b.Detail)
	})
	return slices.Compact(out)
}

// pointer is the JSON Pointer of an instance location.
func pointer(loc []string) string {
	var b strings.Builder
	for _, tok := range loc {
		b.WriteByte('/')
		b.WriteString(escape(tok))
	}
	return b.String()
}

// escape escapes a JSON Pointer token.
func escape(tok string) string {
	return strings.ReplaceAll(strings.ReplaceAll(tok, "~", "~0"), "/", "~1")
}

// number writes a schema's bound: 3, or 0.5.
func number(r *big.Rat) string {
	if r.IsInt() {
		return r.Num().String()
	}
	f, _ := r.Float64()
	return strconv.FormatFloat(f, 'g', -1, 64)
}

// values writes a schema's values as JSON: "a", "b".
func values(vs ...any) string {
	parts := make([]string, len(vs))
	for i, v := range vs {
		b, err := json.Marshal(v)
		if err != nil {
			b = []byte("?")
		}
		parts[i] = string(b)
	}
	return strings.Join(parts, ", ")
}
