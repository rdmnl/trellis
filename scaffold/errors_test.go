package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestKindStatusMatchesHTTPJSON: api/errors.yaml gives each kind of refusal
// the status httpjson.Status answers it with.
func TestKindStatusMatchesHTTPJSON(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), filepath.Join("overlay", "base", "internal", "platform", "httpjson", "httpjson.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	ast.Inspect(f, func(n ast.Node) bool {
		fn, ok := n.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "Status" {
			return true
		}
		for _, stmt := range fn.Body.List[0].(*ast.SwitchStmt).Body.List {
			cc := stmt.(*ast.CaseClause)
			kind := strings.TrimPrefix(cc.List[0].(*ast.SelectorExpr).Sel.Name, "Kind")
			status := cc.Body[0].(*ast.ReturnStmt).Results[0].(*ast.SelectorExpr).Sel.Name
			seen[kind] = 0
			for code := 100; code < 600; code++ {
				if text := http.StatusText(code); text != "" && "Status"+strings.ReplaceAll(text, " ", "") == status {
					seen[kind] = code
				}
			}
		}
		return false
	})
	if len(seen) != len(kindStatus) {
		t.Errorf("httpjson.Status answers %d kinds, api/errors.yaml knows %d", len(seen), len(kindStatus))
	}
	for kind, status := range seen {
		if kindStatus[kind] != status {
			t.Errorf("kind %s: httpjson answers %d, api/errors.yaml says %d", kind, status, kindStatus[kind])
		}
	}
}

// TestPlatformCodesAreTheKernels: every code the platform answers with
// itself is one internal/kernel/problem declares.
func TestPlatformCodesAreTheKernels(t *testing.T) {
	decls, err := codesIn(filepath.Join("overlay", "base", "internal", "kernel", "problem"), "", true)
	if err != nil {
		t.Fatal(err)
	}
	declared := map[string]bool{}
	for _, d := range decls {
		declared[d.code] = true
		if d.means == "" {
			t.Errorf("the kernel's code %s says nothing of what it means", d.code)
		}
	}
	for c := range platformCodes {
		if !declared[c] {
			t.Errorf("platform code %s is not declared in internal/kernel/problem", c)
		}
	}
}

// TestErrors: a module declares its refusals and its fields' codes in its
// contract, a kernel package a shared one; sync lists them, with the
// platform's, in api/errors.yaml; a handler answers them with httpjson.Fail.
// Every other way of making a code fails archtest, and two statuses for one
// code fail sync.
func TestErrors(t *testing.T) {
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
	write(p.moduleFile("orders", "orders.go"), `// Package orders is the contract of the orders module.
package orders

import "context"

// Service is what the orders module does for others.
type Service interface {
	// Place places an order of quantity of name.
	Place(ctx context.Context, name string, quantity int) error
}
`)
	write(p.moduleFile("orders", "errors.go"), `package orders

import "github.com/acme/shop/internal/kernel/problem"

// ErrClosed is returned while the shop takes no orders.
var ErrClosed = problem.Conflict("shop_closed", "the shop takes no orders now")

// The codes of an order's fields.
const (
	CodeTooManyLines problem.Code = "too_many_lines" // the order has more lines than it may
	CodeOutOfStock   problem.Code = "out_of_stock"   // there is not enough of the product
)

// CodeUnknownProduct means the shop sells no such product.
const CodeUnknownProduct problem.Code = "unknown_product"

// Why an order was not sent (its failure_reason).
const (
	ReasonNoStock problem.Reason = "no_stock" // the product ran out before the order was packed
	ReasonRefused problem.Reason = "refused"  // the buyer refused it at the door
)
`)
	write(p.file("internal", "kernel", "money", "money.go"), `// Package money is an amount of money.
package money

import "github.com/acme/shop/internal/kernel/problem"

// Money is an amount, in cents.
type Money struct{ Cents int64 }

// CodeNegative: an amount is below zero.
const CodeNegative problem.Code = "negative_amount"
`)
	app := p.moduleFile("orders", "internal", "app")
	write(filepath.Join(app, "place.go"), `package app

import (
	"context"

	"github.com/acme/shop/internal/kernel/money"
	"github.com/acme/shop/internal/kernel/problem"
	"github.com/acme/shop/internal/modules/orders"
)

// Place places an order, refusing what the shop cannot sell.
func (s *Service) Place(_ context.Context, name string, quantity int) error {
	if name == "closed" {
		return orders.ErrClosed
	}
	var bad []problem.Field
	if name != "tea" {
		bad = append(bad, problem.Field{Pointer: "/name", Code: orders.CodeUnknownProduct})
	}
	if quantity < 0 {
		bad = append(bad, problem.Field{Pointer: "/quantity", Code: money.CodeNegative, Detail: "at least 0"})
	}
	return problem.Fields(bad...)
}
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

// Register adds the module's routes to mux.
func (h *Handler) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /orders", h.place)
}

type placeRequest struct {
	Name     string `+"`json:\"name\"`"+`
	Quantity int    `+"`json:\"quantity\"`"+`
}

func (h *Handler) place(w http.ResponseWriter, r *http.Request) {
	var req placeRequest
	if err := httpjson.Decode(w, r, &req); err != nil {
		httpjson.Fail(w, r, h.logger, err)
		return
	}
	if err := h.svc.Place(r.Context(), req.Name, req.Quantity); err != nil {
		httpjson.Fail(w, r, h.logger, err)
		return
	}
	w.WriteHeader(http.StatusCreated)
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
)

func TestPlace(t *testing.T) {
	mux := http.NewServeMux()
	New(app.NewService(app.Ports{}), slog.New(slog.DiscardHandler)).Register(mux)
	srv := httptest.NewServer(httpjson.Handler(mux, httpjson.Options{TypesURL: "https://docs.example.com/problems/"}))
	t.Cleanup(srv.Close)
	for _, c := range []struct {
		body   string
		status int
		want   []string
	}{
		{`+"`"+`{"name":"tea","quantity":1}`+"`"+`, 201, nil},
		{`+"`"+`{"name":"closed","quantity":1}`+"`"+`, 409, []string{`+"`"+`"detail":"the shop takes no orders now","code":"shop_closed","request_id":"req-1"}`+"`"+`}},
		{`+"`"+`{"name":"cake","quantity":-1}`+"`"+`, 422, []string{`+"`"+`"code":"invalid_input"`+"`"+`,
			`+"`"+`"errors":[{"pointer":"/name","code":"unknown_product"},{"pointer":"/quantity","code":"negative_amount","detail":"at least 0"}]`+"`"+`}},
		{`+"`"+`{"name":"tea","size":"l"}`+"`"+`, 422, []string{`+"`"+`"errors":[{"pointer":"/size","code":"unknown_field"}]`+"`"+`}},
		{`+"`"+`{"name":`+"`"+`, 400, []string{`+"`"+`"type":"https://docs.example.com/problems/malformed_body"`+"`"+`}},
	} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/orders", strings.NewReader(c.body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Request-ID", "req-1")
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != c.status || resp.Header.Get("X-Request-ID") != "req-1" {
			t.Errorf("POST %s = %d (X-Request-ID %q) %s, want %d", c.body, resp.StatusCode, resp.Header.Get("X-Request-ID"), body, c.status)
		}
		for _, w := range c.want {
			if !strings.Contains(string(body), w) {
				t.Errorf("POST %s: %s, want %s", c.body, body, w)
			}
		}
	}
}
`)
	must(p.sync())

	codes, err := os.ReadFile(p.file("api", "errors.yaml"))
	must(err)
	for _, want := range []string{
		"# Code generated by scaffold. DO NOT EDIT.\n",
		"  shop_closed:\n    status: 409\n    kind: conflict\n    in: [problem]\n    by: [orders]\n    means: \"the shop takes no orders now\"\n",
		"  too_many_lines:\n    status: 422\n    in: [field]\n    by: [orders]\n    means: \"the order has more lines than it may\"\n",
		"  unknown_product:\n    status: 422\n    in: [field]\n    by: [orders]\n    means: \"the shop sells no such product.\"\n",
		"  negative_amount:\n    status: 422\n    in: [field]\n    by: [kernel/money]\n    means: \"an amount is below zero.\"\n",
		"  internal:\n    status: 500\n    in: [problem]\n    by: [platform]\n",
		"  invalid_input:\n    status: 422\n    in: [problem]\n    by: [platform]\n",
		"  unknown_field:\n    status: 422\n    in: [field]\n    by: [platform]\n",
		"  route_not_found:\n    status: 404\n    in: [problem]\n    by: [platform]\n",
		"  method_not_allowed:\n    status: 405\n    in: [problem]\n    by: [platform]\n",
		"reasons:\n  orders:\n    no_stock: \"the product ran out before the order was packed\"\n    refused: \"the buyer refused it at the door\"\n",
	} {
		if !strings.Contains(string(codes), want) {
			t.Errorf("api/errors.yaml has no\n%s\n%s", want, codes)
		}
	}
	for _, absent := range []string{"token_required", "wrong_tenant"} {
		if strings.Contains(string(codes), absent) {
			t.Errorf("api/errors.yaml lists %s, of a capability the service does not have", absent)
		}
	}
	goCmd(t, p.root, "build", "./...")
	goCmd(t, p.root, "test", "-count=1", "./...")
	checkRules(t, p.root)

	// Every other way of making a code a client sees.
	contract, err := os.ReadFile(p.moduleFile("orders", "errors.go"))
	must(err)
	write(p.moduleFile("orders", "errors.go"), string(contract)+`
const CodeSilent problem.Code = "silent"

const ReasonSilent problem.Reason = "silent"

// ErrComputed is a refusal whose code is not written in it.
var ErrComputed = problem.NotFound(CodeSilent, "no such thing")
`)
	write(filepath.Join(app, "bad.go"), `package app

import (
	"strings"

	"github.com/acme/shop/internal/kernel/problem"
	"github.com/acme/shop/internal/modules/orders"
)

// ErrHere is a refusal outside the contract.
var ErrHere = problem.Conflict("here", "declared in the app")

// CodeHere is a code outside the contract.
const CodeHere problem.Code = "code_here"

const untyped = "untyped_code"

// ReasonHere is a reason outside the contract.
const ReasonHere problem.Reason = "reason_here"

const untypedReason = "untyped_reason"

// goodReason is how a stored reason is read back, and none told apart.
func goodReason(stored string) (problem.Reason, bool) {
	if r := problem.Reason(stored); r != "" && r != orders.ReasonRefused {
		return r, true
	}
	return "", false
}

func badReason(r *problem.Reason) bool {
	*r = "reason_written"
	*r = problem.Reason("reason_converted")
	return *r == untypedReason
}

var _, _ = goodReason, badReason

func bad(name string) (error, problem.Field, problem.Field, problem.Code, error) {
	return problem.NotFound("made_on_the_spot", "x"),
		problem.Field{Pointer: "/x", Code: "written_here"},
		problem.Field{Pointer: "/y", Code: untyped},
		problem.Code(strings.ToLower(name)),
		problem.Error{Kind: problem.KindConflict, Code: CodeHere}
}

var _ = bad
`)
	httpapiSrc, err := os.ReadFile(filepath.Join(api, "httpapi.go"))
	must(err)
	write(filepath.Join(api, "httpapi.go"), strings.Replace(string(httpapiSrc), "	w.WriteHeader(http.StatusCreated)\n",
		"	httpjson.Error(w, r, http.StatusTeapot, \"teapot\", \"\")\n	httpjson.ErrorWith(w, r, http.StatusTeapot, \"teapot\", \"\", nil)\n", 1))
	must(p.sync())
	out, err := goTest(p.root, "./internal/archtest").CombinedOutput()
	if err == nil {
		t.Fatal("archtest passed with codes made outside their declarations")
	}
	for _, want := range []string{
		"declares the code CodeSilent without saying what it means",
		"declares the refusal ErrComputed without its code and detail written in it",
		"declares the refusal ErrHere outside a contract",
		"declares the code CodeHere outside a contract",
		"makes a refusal where it is used",
		`writes the code "written_here" where it is used`,
		"uses the untyped constant untyped as a code",
		"converts a value to problem.Code",
		"builds a problem.Error",
		"answers with httpjson.Error\n",
		"declares the reason ReasonSilent without saying what it means",
		"declares the reason ReasonHere outside a contract",
		`writes the reason "reason_written" where it is used`,
		`writes the reason "reason_converted" where it is used`,
		"uses the untyped constant untypedReason as a reason",
		"answers with httpjson.ErrorWith",
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("archtest does not report %q:\n%s", want, out)
		}
	}
	if n := strings.Count(string(out), "the reason "); n != 4 {
		t.Errorf("archtest reports %d uses of reasons, want 4: none of goodReason's\n%s", n, out)
	}
	must(os.Remove(filepath.Join(app, "bad.go")))
	write(filepath.Join(api, "httpapi.go"), string(httpapiSrc))

	// One code, one status; codes in snake_case.
	write(p.moduleFile("orders", "errors.go"), string(contract)+`
// ErrNoStock is returned when nothing is left.
var ErrNoStock = problem.NotFound("shop_closed", "nothing is left")
`)
	if err := p.sync(); err == nil || !strings.Contains(err.Error(), "the code shop_closed is a 409 at") || !strings.Contains(err.Error(), "and a 404 at") {
		t.Errorf("sync with one code of two statuses: %v", err)
	}
	write(p.moduleFile("orders", "errors.go"), string(contract)+`
// ErrNoStock is returned when nothing is left.
var ErrNoStock = problem.NotFound("NoStock", "nothing is left")
`)
	if err := p.sync(); err == nil || !strings.Contains(err.Error(), `the code "NoStock" is not snake_case`) {
		t.Errorf("sync with a code not in snake_case: %v", err)
	}
	write(p.moduleFile("orders", "errors.go"), string(contract)+`
// ReasonGone is no_stock, again.
const ReasonGone problem.Reason = "no_stock"
`)
	if err := p.sync(); err == nil || !strings.Contains(err.Error(), "the reason no_stock is declared at") {
		t.Errorf("sync with one reason declared twice: %v", err)
	}
	write(p.moduleFile("orders", "errors.go"), string(contract))
	must(p.sync())
}
