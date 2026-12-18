package openapi_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/problem"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/openapi"
)

// shop is a spec as scaffold sync embeds it: api/openapi/shop.yaml, in JSON.
const shop = `{
  "openapi": "3.1.1",
  "info": {"title": "shop", "version": "1"},
  "servers": [{"url": "https://api.example.com"}],
  "paths": {
    "/orders": {
      "post": {
        "operationId": "placeOrder",
        "requestBody": {"required": true, "content": {"application/json": {"schema": {"$ref": "#/components/schemas/NewOrder"}}}},
        "responses": {"201": {"description": "placed"}, "default": {"$ref": "#/components/responses/Problem"}}
      },
      "get": {
        "operationId": "listOrders",
        "responses": {"200": {"description": "the orders"}, "default": {"$ref": "#/components/responses/Problem"}}
      }
    },
    "/orders/{id}": {
      "patch": {
        "operationId": "changeOrder",
        "requestBody": {"$ref": "#/components/requestBodies/Change"},
        "responses": {"200": {"description": "changed"}, "default": {"$ref": "#/components/responses/Problem"}}
      }
    },
    "/files/{path}": {
      "put": {
        "operationId": "putFile",
        "requestBody": {"content": {"application/octet-stream": {}}},
        "responses": {"204": {"description": "stored"}, "default": {"$ref": "#/components/responses/Problem"}}
      }
    }
  },
  "components": {
    "requestBodies": {
      "Change": {"content": {"application/merge-patch+json": {"schema": {
        "type": "object", "minProperties": 1, "additionalProperties": false,
        "properties": {"note": {"type": ["string", "null"]}}
      }}}}
    },
    "responses": {
      "Problem": {"description": "a problem", "content": {"application/problem+json": {"schema": {"type": "object"}}}}
    },
    "schemas": {
      "NewOrder": {
        "type": "object",
        "additionalProperties": false,
        "required": ["title", "lines"],
        "properties": {
          "title": {"type": "string", "minLength": 2, "maxLength": 4},
          "email": {"type": "string", "format": "email"},
          "code": {"type": "string", "pattern": "^[A-Z]{3}$"},
          "kind": {"type": "string", "enum": ["a", "b"]},
          "x/y": {"type": "integer", "exclusiveMinimum": 0.5},
          "lines": {
            "type": "array", "minItems": 1, "maxItems": 3,
            "items": {"type": "object", "required": ["qty"], "properties": {"qty": {"type": "integer", "minimum": 1, "maximum": 9}}}
          }
        }
      }
    }
  }
}`

func load(t *testing.T, specs map[string]string) *openapi.API {
	t.Helper()
	a, err := openapi.Load(specs)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func fieldsOf(t *testing.T, err error) []string {
	t.Helper()
	in, ok := errors.AsType[*problem.InvalidInput](err)
	if !ok {
		t.Fatalf("got %v, want a problem.Fields", err)
	}
	var out []string
	for _, f := range in.Fields {
		out = append(out, f.Pointer+" "+string(f.Code)+": "+f.Detail)
	}
	return out
}

func TestCheckBody(t *testing.T) {
	a := load(t, map[string]string{"shop": shop})
	body := `{"title":"ééééé","email":"nope","code":"ab","kind":"c","x/y":0,"extra":1,"lines":[{"qty":0},{"qty":"x"},{}]}`
	got := fieldsOf(t, a.CheckBody("POST /orders", []byte(body)))
	want := []string{
		"/code invalid_format: must match ^[A-Z]{3}$",
		"/email invalid_format: must be a valid email",
		"/extra unknown_field: is not a field of this body",
		"/kind invalid_value: must be one of \"a\", \"b\"",
		"/lines/0/qty too_small: must be at least 1",
		"/lines/1/qty invalid_type: must be of type integer",
		"/lines/2/qty required: is required",
		"/title too_long: must be at most 4 characters",
		"/x~1y too_small: must be more than 0.5",
	}
	if !slices.Equal(got, want) {
		t.Errorf("fields:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if strings.Contains(strings.Join(got, " "), "nope") {
		t.Error("a detail repeats the request's value")
	}

	for _, c := range []struct {
		pattern, body string
		want          []string // nil: it passes
	}{
		{"POST /orders", `{"title":"éééé","lines":[{"qty":9}]}`, nil}, // four characters, not eight bytes
		{"POST /orders", `{}`, []string{"/lines required: is required", "/title required: is required"}},
		{"POST /orders", `[]`, []string{" invalid_type: must be of type object"}},
		{"POST /orders", `{"title":"ab","lines":[]}`, []string{"/lines too_short: must have at least 1 items"}},
		{"PATCH /orders/{id}", `{}`, []string{" too_short: must have at least 1 fields"}}, // a $ref body, a +json type
		{"PATCH /orders/{id}", `{"note":null}`, nil},
		{"PUT /files/{path...}", `{"any":"thing"}`, nil},                // no JSON body schema
		{"GET /orders", `{"any":"thing"}`, nil},                         // no body
		{"POST /elsewhere", `{"any":"thing"}`, nil},                     // in no spec
		{"POST /orders", `not json`, nil},                               // Decode answers it
		{"POST /orders/{$}", `{"title":"ab","lines":[{"qty":1}]}`, nil}, // {$} is the same path
	} {
		err := a.CheckBody(c.pattern, []byte(c.body))
		if c.want == nil {
			if err != nil {
				t.Errorf("%s %s: %v", c.pattern, c.body, err)
			}
			continue
		}
		if got := fieldsOf(t, err); !slices.Equal(got, c.want) {
			t.Errorf("%s %s: %q, want %q", c.pattern, c.body, got, c.want)
		}
	}
}

func TestRoute(t *testing.T) {
	for pattern, want := range map[string]string{
		"POST /orders":          "POST /orders",
		"GET /files/{path...}":  "GET /files/{path}",
		"GET /{$}":              "GET /",
		"GET   /a/{id}/{$}":     "GET /a/{id}/",
		"/orders":               "",
		"GET example.com/x":     "",
		"GET example.com/x/{y}": "",
	} {
		if got := openapi.Route(pattern); got != want {
			t.Errorf("Route(%q) = %q, want %q", pattern, got, want)
		}
	}
}

func TestOperations(t *testing.T) {
	ops, err := openapi.Operations(map[string]string{"shop": shop})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, op := range ops {
		got = append(got, op.Spec+" "+op.Route+" "+op.ID)
	}
	want := []string{"shop PUT /files/{path} putFile", "shop GET /orders listOrders", "shop POST /orders placeOrder", "shop PATCH /orders/{id} changeOrder"}
	if !slices.Equal(got, want) {
		t.Errorf("operations %q, want %q", got, want)
	}
}

func TestLoadRefusesWhatItCannotCheck(t *testing.T) {
	for name, schema := range map[string]string{
		"a $ref outside the spec": `{"$ref": "https://example.com/order.json"}`,
		"a lookahead":             `{"type": "string", "pattern": "^(?=a)"}`,
		"an unknown type":         `{"type": "text"}`,
	} {
		spec := `{"openapi": "3.1.0", "paths": {"/x": {"post": {"requestBody": {"content": {"application/json": {"schema": ` + schema + `}}}}}}}`
		if _, err := openapi.Load(map[string]string{"s": spec}); err == nil {
			t.Errorf("%s: Load took it", name)
		}
	}
	if _, err := openapi.Load(map[string]string{"a": shop, "b": shop}); err == nil || !strings.Contains(err.Error(), "another spec") {
		t.Errorf("the same operations in two specs: %v", err)
	}
}

func TestCheck(t *testing.T) {
	if errs := openapi.Check(map[string]string{"shop": shop}); len(errs) > 0 {
		t.Fatalf("the shop spec: %v", errs)
	}
	bad := `{
  "openapi": "3.0.3",
  "servers": [{"url": "https://api.example.com/v1"}],
  "paths": {
    "orders": {"get": {"operationId": "listOrders", "responses": {"default": {"description": "x"}}}},
    "/a": {"get": {"responses": {"default": {"$ref": "#/components/responses/Nope"}}}, "query": {}},
    "/b": {"$ref": "#/components/pathItems/B"}
  }
}`
	var got []string
	for _, err := range openapi.Check(map[string]string{"bad": bad, "shop": shop}) {
		got = append(got, err.Error())
	}
	for _, want := range []string{
		`api/openapi/bad.yaml: openapi is "3.0.3"`,
		`api/openapi/bad.yaml: server "https://api.example.com/v1" adds a path`,
		`api/openapi/bad.yaml: path "orders" does not start with /`,
		`api/openapi/bad.yaml: GET /a has no operationId`,
		`api/openapi/bad.yaml: GET /a: its default response is not a problem`,
		`api/openapi/bad.yaml: path /a: query is not supported`,
		`api/openapi/bad.yaml: path /b: $ref is not supported`,
		`api/openapi/bad.yaml: GET orders: its default response is not a problem`,
		`api/openapi/shop.yaml: GET /orders: operationId listOrders is bad GET orders's too`,
	} {
		if !slices.ContainsFunc(got, func(g string) bool { return strings.HasPrefix(g, want) }) {
			t.Errorf("no error %q in:\n%s", want, strings.Join(got, "\n"))
		}
	}
	twice := openapi.Check(map[string]string{"a": shop, "b": strings.ReplaceAll(shop, `"operationId": "`, `"operationId": "b_`)})
	if len(twice) == 0 || !strings.Contains(twice[0].Error(), "is an operation of api/openapi/a.yaml too") {
		t.Errorf("the same operation in two specs: %v", twice)
	}
}

// TestReadOnlyMark: an operation marked x-tenant-read-only: allowed stays
// open while its tenant is read-only; the mark takes that one value, on a
// request that writes.
func TestReadOnlyMark(t *testing.T) {
	marked := strings.Replace(shop, `"operationId": "changeOrder",`, `"operationId": "changeOrder", "x-tenant-read-only": "allowed",`, 1)
	if errs := openapi.Check(map[string]string{"shop": marked}); len(errs) > 0 {
		t.Fatalf("a marked write: %v", errs)
	}
	open, err := openapi.OpenWhenReadOnly(map[string]string{"shop": marked})
	if err != nil {
		t.Fatal(err)
	}
	for pattern, want := range map[string]bool{"PATCH /orders/{id}": true, "POST /orders": false, "PATCH /orders": false} {
		if open(pattern) != want {
			t.Errorf("open(%q) = %v, want %v", pattern, !want, want)
		}
	}
	for _, c := range []struct{ spec, want string }{
		{strings.Replace(shop, `"operationId": "changeOrder",`, `"operationId": "changeOrder", "x-tenant-read-only": "yes",`, 1),
			"PATCH /orders/{id}: x-tenant-read-only is yes: the one value is allowed"},
		{strings.Replace(shop, `"operationId": "listOrders",`, `"operationId": "listOrders", "x-tenant-read-only": "allowed",`, 1),
			"GET /orders: x-tenant-read-only marks a request that writes; a GET is never refused"},
	} {
		errs := openapi.Check(map[string]string{"shop": c.spec})
		if len(errs) != 1 || !strings.Contains(errs[0].Error(), c.want) {
			t.Errorf("Check: %v, want %q", errs, c.want)
		}
	}
}
