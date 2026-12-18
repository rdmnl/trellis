package main

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenAPIVersions(t *testing.T) {
	f, err := os.Open("go.mod")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	required := map[string]string{}
	s := bufio.NewScanner(f)
	for s.Scan() {
		fields := strings.Fields(strings.TrimPrefix(strings.TrimSpace(s.Text()), "require "))
		if len(fields) >= 2 {
			required[fields[0]] = fields[1]
		}
	}
	for _, m := range append([]string{yamlModule}, openapiModules...) {
		path, version, _ := strings.Cut(m, "@")
		if required[path] != version {
			t.Errorf("enable openapi gets %s, this module requires %s", m, required[path])
		}
	}
}

func TestSpecJSON(t *testing.T) {
	got, err := specJSON([]byte("info:\n  version: 2024-01-01\n  description: run `go test`\nbase: &b {type: string}\nalias: *b\nresponses:\n  200: {description: ok}\nn: 0x1F\nnothing: ~\n"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"version": "2024-01-01"`, `"description": "run \u0060go test\u0060"`, `"alias": {`, `"200": {`, `"n": 31`, `"nothing": null`} {
		if !strings.Contains(string(got), want) {
			t.Errorf("no %s in\n%s", want, got)
		}
	}
	if strings.Contains(string(got), "`") {
		t.Errorf("a raw backtick, which a Go raw string cannot hold:\n%s", got)
	}
	for src, want := range map[string]string{
		"a: &x {b: 1}\nc:\n  <<: *x\n": "merge key",
		"a: .inf\n":                    "JSON cannot hold",
		"? [a, b]\n: c\n":              "not text",
		"":                             "empty",
		"a: [\n":                       "yaml",
	} {
		if _, err := specJSON([]byte(src)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("specJSON(%q) = %v, want an error saying %q", src, err, want)
		}
	}
}

// TestOpenAPI: enable openapi gives the service a first spec; sync embeds
// the specs; httpjson.Decode checks each body against its operation's
// schema, answering what is wrong field by field; archtest keeps the
// operations and the modules' routes the same, and the specs to the
// conventions.
func TestOpenAPI(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, text string) {
		t.Helper()
		must(os.MkdirAll(filepath.Dir(name), 0o755))
		must(os.WriteFile(name, []byte(text), 0o644))
	}
	must(p.newModule("orders"))
	must(p.addAdapter("orders", "httpapi"))
	must(p.enable("openapi"))
	spec := p.file("api", "openapi", "shop.yaml")
	first, err := os.ReadFile(spec)
	must(err)
	for _, want := range []string{"openapi: 3.1.1", "title: shop", "Problem:", "application/problem+json"} {
		if !strings.Contains(string(first), want) {
			t.Errorf("the first spec has no %q:\n%s", want, first)
		}
	}
	goCmd(t, p.root, "build", "./...")
	checkRules(t, p.root) // a spec with no operation, and no route

	write(spec, `openapi: 3.1.1
info:
  title: shop
  version: 2024-01-01
  description: The shop's API; try `+"`curl`"+`.
paths:
  /orders:
    post:
      operationId: placeOrder
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              additionalProperties: false
              required: [name, quantity]
              properties:
                name: {type: string, minLength: 2, maxLength: 20}
                quantity: {type: integer, minimum: 1}
                note: &note {type: [string, "null"], maxLength: 5}
      responses:
        201: {description: Placed.}
        default: &problem {$ref: "#/components/responses/Problem"}
  /orders/{id}:
    get:
      operationId: getOrder
      parameters:
        - {name: id, in: path, required: true, schema: {type: string}}
      responses:
        200: {description: The order.}
        default: *problem
components:
  responses:
    Problem:
      description: A problem.
      content:
        application/problem+json:
          schema: {type: object}
`)
	api := p.moduleFile("orders", "internal", "adapter", "httpapi")
	write(filepath.Join(api, "httpapi.go"), `// Package httpapi serves the orders module over HTTP.
package httpapi

import (
	"log/slog"
	"net/http"

	"github.com/acme/shop/internal/modules/orders"
	"github.com/acme/shop/internal/platform/httpjson"
)

// Handler serves the orders module's endpoints.
type Handler struct {
	svc    orders.Service
	logger *slog.Logger
}

// New returns a Handler serving svc.
func New(svc orders.Service, logger *slog.Logger) *Handler {
	return &Handler{svc: svc, logger: logger}
}

// base is the path every route of the module is under.
const base = "/orders"

// Register adds the module's routes to mux.
func (h *Handler) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST "+base, h.place)
	mux.HandleFunc("GET "+base+"/{id}", h.get)
}

type placeRequest struct {
	Name     string  `+"`json:\"name\"`"+`
	Quantity int     `+"`json:\"quantity\"`"+`
	Note     *string `+"`json:\"note\"`"+`
}

func (h *Handler) place(w http.ResponseWriter, r *http.Request) {
	var req placeRequest
	if err := httpjson.Decode(w, r, &req); err != nil {
		httpjson.Fail(w, r, h.logger, err)
		return
	}
	w.WriteHeader(http.StatusCreated)
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	httpjson.Write(w, r, http.StatusOK, map[string]string{"id": r.PathValue("id")})
}
`)
	write(filepath.Join(api, "httpapi_test.go"), `package httpapi

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/shop/internal/modules/orders/internal/app"
	"github.com/acme/shop/internal/platform/httpjson"
	"github.com/acme/shop/internal/platform/openapi"
	"github.com/acme/shop/internal/wire/apispec"
)

func TestPlace(t *testing.T) {
	specs, err := openapi.Load(apispec.Specs())
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	New(app.NewService(app.Ports{}), slog.New(slog.DiscardHandler)).Register(mux)
	srv := httptest.NewServer(httpjson.Handler(mux, httpjson.Options{Schemas: specs}))
	t.Cleanup(srv.Close)
	for _, c := range []struct {
		body   string
		status int
		want   string
	}{
		{`+"`"+`{"name":"tea","quantity":1,"note":null}`+"`"+`, 201, ""},
		{`+"`"+`{"name":"t","quantity":0,"size":"l","note":"too long"}`+"`"+`, 422, `+"`"+`"errors":[{"pointer":"/name","code":"too_short","detail":"must be at least 2 characters"},{"pointer":"/note","code":"too_long","detail":"must be at most 5 characters"},{"pointer":"/quantity","code":"too_small","detail":"must be at least 1"},{"pointer":"/size","code":"unknown_field","detail":"is not a field of this body"}]`+"`"+`},
		{`+"`"+`{}`+"`"+`, 422, `+"`"+`"errors":[{"pointer":"/name","code":"required","detail":"is required"},{"pointer":"/quantity","code":"required","detail":"is required"}]`+"`"+`},
		{`+"`"+`{"name":`+"`"+`, 400, `+"`"+`"code":"malformed_body"`+"`"+`},
	} {
		resp, err := http.Post(srv.URL+"/orders", "application/json", strings.NewReader(c.body))
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != c.status || !strings.Contains(string(body), c.want) {
			t.Errorf("POST %s = %d %s, want %d %s", c.body, resp.StatusCode, body, c.status, c.want)
		}
	}
}
`)
	must(p.sync())
	embedded, err := os.ReadFile(p.file("internal", "wire", "apispec", "apispec_gen.go"))
	must(err)
	for _, want := range []string{"// Code generated by scaffold. DO NOT EDIT.", "package apispec", `"shop": ` + "`{", `"version": "2024-01-01"`,
		`try \u0060curl\u0060`, `"201": {`, `"/orders/{id}": {`} {
		if !strings.Contains(string(embedded), want) {
			t.Errorf("apispec_gen.go has no %s", want)
		}
	}
	goCmd(t, p.root, "build", "./...")
	goCmd(t, p.root, "test", "-count=1", "./...")
	checkRules(t, p.root)

	// A route in no spec, a pattern the check cannot read, an operation no
	// module serves, and a spec that breaks the conventions.
	src, err := os.ReadFile(filepath.Join(api, "httpapi.go"))
	must(err)
	write(filepath.Join(api, "httpapi.go"), strings.Replace(string(src), "	mux.HandleFunc(\"GET \"+base+\"/{id}\", h.get)\n",
		"	mux.HandleFunc(\"DELETE \"+base+\"/{id}\", h.get)\n	for _, p := range []string{\"GET /a\"} {\n		mux.HandleFunc(p, h.get)\n	}\n", 1))
	yaml, err := os.ReadFile(spec)
	must(err)
	write(spec, strings.Replace(string(yaml), "      operationId: placeOrder\n", "", 1))
	write(p.file("api", "openapi", "admin.yaml"), `openapi: 3.1.0
info: {title: admin, version: "1"}
servers: [{url: "https://admin.example.com/v1"}]
paths:
  /orders:
    post:
      operationId: forcePlace
      responses: {default: {description: no problem}}
`)
	must(p.sync())
	out, err := goTest(p.root, "./internal/archtest").CombinedOutput()
	if err == nil {
		t.Fatal("archtest passed with the routes and the specs apart")
	}
	for _, want := range []string{
		`route "DELETE /orders/{id}" is no operation of an API spec`,
		"a route whose pattern is not a constant",
		"operation getOrder (GET /orders/{id}) of api/openapi/shop.yaml is no module's route",
		"api/openapi/shop.yaml: POST /orders has no operationId",
		"api/openapi/shop.yaml: POST /orders is an operation of api/openapi/admin.yaml too",
		`api/openapi/admin.yaml: server "https://admin.example.com/v1" adds a path`,
		"api/openapi/admin.yaml: POST /orders: its default response is not a problem",
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("archtest does not say %q:\n%s", want, out)
		}
	}

	write(p.file("api", "openapi", "old.yml"), "openapi: 3.1.0\n")
	if err := p.sync(); err == nil || !strings.Contains(err.Error(), "name an API spec <name>.yaml") {
		t.Errorf("sync with a .yml spec: %v", err)
	}
	must(os.Remove(p.file("api", "openapi", "old.yml")))
	write(p.file("api", "openapi", "admin.yaml"), "openapi: [\n")
	if err := p.sync(); err == nil || !strings.Contains(err.Error(), "admin.yaml") {
		t.Errorf("sync with a spec that is not YAML: %v", err)
	}
}
