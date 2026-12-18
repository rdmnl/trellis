package main

import (
	"fmt"
	"os"
	"path/filepath"
)

// openapiModules are the JSON Schema validator's modules enable openapi
// requires, at the versions this module requires (TestOpenAPIVersions).
var openapiModules = []string{
	"github.com/santhosh-tekuri/jsonschema/v6@v6.0.3",
}

func (p *project) openapi() bool {
	return exists(p.file("internal", "platform", "openapi"))
}

// enableOpenAPI turns the openapi capability on: the service's API specs,
// in api/openapi, against which httpjson.Decode checks request bodies, and
// whose operations archtest keeps the same as the modules' routes. It
// writes a first spec when there is none.
func (p *project) enableOpenAPI() error {
	if p.openapi() {
		return fmt.Errorf("openapi is already enabled")
	}
	if err := p.checkArchtestTest(); err != nil {
		return err
	}
	specs, err := filepath.Glob(p.file("api", "openapi", "*.yaml"))
	if err != nil {
		return err
	}
	if len(specs) == 0 {
		name, err := p.firstSpecName()
		if err != nil {
			return err
		}
		if err := p.create(p.file("api", "openapi", name+".yaml"), "openapi_spec", tmplOpenAPISpec, data{Service: name}); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(p.file("internal", "platform", "openapi"), 0o755); err != nil {
		return err
	}
	if err := p.goCmd(append([]string{"get"}, openapiModules...)...); err != nil {
		return err
	}
	if err := p.sync(); err != nil {
		return err
	}
	if err := p.goCmd("mod", "tidy"); err != nil {
		return err
	}
	p.note("updated", p.file("go.mod"))
	return nil
}

// firstSpecName names the first spec after the service's binary
// (cmd/<service>), else "api".
func (p *project) firstSpecName() (string, error) {
	dirs, err := os.ReadDir(p.file("cmd"))
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	for _, d := range dirs {
		if d.IsDir() && d.Name() != "migrate" && specName.MatchString(d.Name()) {
			return d.Name(), nil
		}
	}
	return "api", nil
}

// syncOpenAPI writes internal/wire/apispec: every spec of api/openapi, as
// JSON, for the service to embed. What a spec says is checked by archtest
// (openapi.Check) and when the service starts (openapi.Load); here, only
// that it is YAML that JSON can hold.
func (p *project) syncOpenAPI() error {
	src, err := apispecSource(p.file("api", "openapi"))
	if err != nil {
		return seeDocs("openapi", err)
	}
	src = append([]byte(genHeader), src...)
	return p.writeGenerated(p.file("internal", "wire", "apispec", "apispec_gen.go"), src)
}

// tmplOpenAPISpec is the first API spec enable openapi writes: the Problem
// every error response is, and no operation yet.
const tmplOpenAPISpec = `# The {{.Service}} API. Every route a module registers is an operation here,
# its path the route's full path, and every operation is a module's route;
# archtest checks both, and httpjson.Decode checks each request body against
# its operation's schema (go tool scaffold docs openapi). After editing,
# run go tool scaffold sync.
openapi: 3.1.1
info:
  title: {{.Service}}
  version: 0.1.0
paths: {}
#  /orders/{id}:
#    get:
#      operationId: getOrder
#      parameters:
#        - {name: id, in: path, required: true, schema: {type: string}}
#      responses:
#        "200":
#          description: The order.
#          content:
#            application/json:
#              schema: {$ref: "#/components/schemas/Order"}
#        default: {$ref: "#/components/responses/Problem"}
components:
  responses:
    Problem:
      description: >-
        A problem (RFC 9457). Clients act on its code: api/errors.yaml lists
        every code the service answers with.
      content:
        application/problem+json:
          schema: {$ref: "#/components/schemas/Problem"}
  schemas:
    Problem:
      type: object
      required: [type, title, status, code]
      properties:
        type: {type: string, description: "The problem type: PROBLEM_TYPES_URL followed by the code, else about:blank."}
        title: {type: string, description: "The status's text."}
        status: {type: integer, description: "The HTTP status code."}
        detail: {type: string, description: "This occurrence, in English, for developers."}
        code: {type: string, description: "What clients act on: one of api/errors.yaml."}
        request_id: {type: string, description: "The request, in the service's logs (X-Request-ID)."}
        errors:
          type: array
          description: The fields at fault, for invalid input (code invalid_input).
          items:
            type: object
            required: [pointer, code]
            properties:
              pointer: {type: string, description: "The field, as a JSON Pointer (RFC 6901) into the request body."}
              code: {type: string, description: "What is wrong with it: a field code of api/errors.yaml."}
              detail: {type: string}
      additionalProperties: true
`

// tmplOpenAPICheck is the archtest check of the openapi capability.
const tmplOpenAPICheck = `package archtest

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/types"

	"github.com/rdmnl/trellis/archtest/engine"

	"{{.Imp}}/internal/platform/openapi"
	"{{.Imp}}/internal/wire/apispec"
)

// routesMatchTheSpecs is the scaffold's check of the openapi capability:
// the API specs (api/openapi) keep the service's conventions
// (openapi.Check), and their operations are the modules' routes: every
// route a module registers on a ServeMux is an operation of one spec, and
// every operation is a module's route.
func routesMatchTheSpecs(r *engine.Repo) []engine.Violation {
	const docs = "go tool scaffold docs openapi"
	specs := apispec.Specs()
	var vs []engine.Violation
	for _, err := range openapi.Check(specs) {
		vs = append(vs, engine.Violation{Rule: "scaffold-openapi", Check: "specs", Msg: err.Error(),
			Fix: "edit the spec, then run go tool scaffold sync (" + docs + ")"})
	}
	ops, err := openapi.Operations(specs)
	if err != nil {
		return append(vs, engine.Violation{Rule: "scaffold-openapi", Check: "specs", Msg: err.Error(), Fix: "run go tool scaffold sync"})
	}
	inSpec := map[string]bool{}
	for _, op := range ops {
		inSpec[op.Route] = true
	}
	served := map[string]bool{}
	for _, p := range r.SortedPkgs() {
		if p.Module == "" {
			continue
		}
		for _, f := range p.NonTestFiles() {
			if f.Generated {
				continue
			}
			ast.Inspect(f.AST, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) != 2 {
					return true
				}
				sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
				if !ok {
					return true
				}
				fn, _ := f.Info.Uses[sel.Sel].(*types.Func)
				if fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != "net/http" || (fn.Name() != "Handle" && fn.Name() != "HandleFunc") {
					return true
				}
				if recv := fn.Signature().Recv(); recv == nil || types.TypeString(recv.Type(), nil) != "*net/http.ServeMux" {
					return true
				}
				v := engine.Violation{Rule: "scaffold-openapi", Check: "routes", Pkg: p.Rel, Pos: r.Pos(call.Pos())}
				tv := f.Info.Types[call.Args[0]]
				if tv.Value == nil || tv.Value.Kind() != constant.String {
					v.Msg = "a route whose pattern is not a constant, which cannot be found in the API specs"
					v.Fix = "write the pattern as a constant: \"POST /orders/{id}\", or a const base followed by the path (" + docs + ")"
					vs = append(vs, v)
					return true
				}
				pattern := constant.StringVal(tv.Value)
				route := openapi.Route(pattern)
				switch {
				case route == "":
					v.Msg = fmt.Sprintf("route %q has no method, or names a host: an operation is a method and a path", pattern)
					v.Fix = "write the pattern as METHOD /path (" + docs + ")"
				case !inSpec[route]:
					v.Msg = fmt.Sprintf("route %q is no operation of an API spec", pattern)
					v.Fix = "add the operation " + route + " to a spec of api/openapi, then run go tool scaffold sync (" + docs + ")"
				default:
					served[route] = true
					return true
				}
				vs = append(vs, v)
				return true
			})
		}
	}
	for _, op := range ops {
		if !served[op.Route] {
			vs = append(vs, engine.Violation{Rule: "scaffold-openapi", Check: "routes",
				Msg: fmt.Sprintf("operation %s (%s) of api/openapi/%s.yaml is no module's route", op.ID, op.Route, op.Spec),
				Fix: "register the route in the module's httpapi, or remove the operation from the spec (" + docs + ")"})
		}
	}
	return vs
}
`
