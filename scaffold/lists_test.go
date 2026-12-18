package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestLists builds the lists the guide shows (docs lists), from the guide's
// own lines, on PostgreSQL: the module compiles and passes the rules and the
// linters, every row comes once while others are added, and what a client gets
// wrong is answered 422.
func TestLists(t *testing.T) {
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
	_, section, ok := strings.Cut(guide, "\n## Lists (pagination)\n")
	if !ok {
		t.Fatal("the guide has no section on lists")
	}
	section, _, _ = strings.Cut(section, "\n## ")
	shown := map[string][]string{}
	for _, m := range regexp.MustCompile("(?s)\n```(go|sql)\n(.*?)\n```\n").FindAllStringSubmatch(section, -1) {
		shown[m[1]] = append(shown[m[1]], m[2])
	}
	if len(shown["go"]) != 4 || len(shown["sql"]) != 2 {
		t.Fatalf("the guide shows %d Go examples and %d queries, want a handler, a store, an app and a store, and two queries", len(shown["go"]), len(shown["sql"]))
	}

	must(p.enable("postgres"))
	must(p.newModule("orders"))
	must(p.addAdapter("orders", "store"))
	must(p.addAdapter("orders", "httpapi"))
	write(p.moduleFile("orders", "orders.go"), `// Package orders is the contract of the orders module.
package orders

import (
	"context"
	"uuid"

	"github.com/acme/shop/internal/kernel/paging"
)

// Order is an order.
type Order struct {
	ID   uuid.UUID
	Name string
}

// Service is what the orders module does for others.
type Service interface {
	// Orders returns a page of the orders, the newest first.
	Orders(ctx context.Context, q paging.CursorQuery) (paging.CursorPage[Order], error)
	// OrdersByName returns a page of the orders, by name.
	OrdersByName(ctx context.Context, q paging.NumberQuery) (paging.NumberPage[Order], error)
}
`)
	ports := p.moduleFile("orders", "internal", "app", "ports.go")
	src, err := os.ReadFile(ports)
	must(err)
	store := regexp.MustCompile(`(?s)type Store interface \{.*?\n\}`)
	if !store.Match(src) {
		t.Fatalf("ports.go has no Store:\n%s", src)
	}
	text := store.ReplaceAllString(string(src), `type Store interface {
	Orders(ctx context.Context, q paging.CursorQuery) (paging.CursorPage[orders.Order], error)
	OrdersByName(ctx context.Context, q paging.NumberQuery) (paging.NumberPage[orders.Order], error)
}`)
	imports := "\n\t\"github.com/acme/shop/internal/kernel/paging\"\n\t\"github.com/acme/shop/internal/modules/orders\"\n"
	if strings.Contains(text, "import (") {
		text = strings.Replace(text, "import (\n", "import (\n\t\"context\"\n"+imports, 1)
	} else {
		text = strings.Replace(text, "package app\n", "package app\n\nimport (\n\t\"context\"\n"+imports+")\n", 1)
	}
	write(ports, text)
	write(p.moduleFile("orders", "internal", "app", "lists.go"), `package app

import (
	"context"
	"slices"

	"github.com/acme/shop/internal/kernel/paging"
	"github.com/acme/shop/internal/modules/orders"
)

`+shown["go"][2]+`

// mayRead leaves out the secret orders.
func (s *Service) mayRead(_ context.Context, items []orders.Order) ([]orders.Order, error) {
	return slices.DeleteFunc(items, func(o orders.Order) bool { return o.Name == "secret" }), nil
}

// OrdersByName returns a page of the orders, by name.
func (s *Service) OrdersByName(ctx context.Context, q paging.NumberQuery) (paging.NumberPage[orders.Order], error) {
	return s.ports.Store.OrdersByName(ctx, q)
}
`)
	write(p.moduleFile("orders", "internal", "app", "lists_test.go"), `package app

import (
	"context"
	"slices"
	"strconv"
	"testing"

	"github.com/acme/shop/internal/kernel/paging"
	"github.com/acme/shop/internal/modules/orders"
)

// names is a store of orders by name.
type names []string

func (n names) Orders(_ context.Context, q paging.CursorQuery) (paging.CursorPage[orders.Order], error) {
	from, err := paging.Key(q, 0)
	if err != nil {
		return paging.CursorPage[orders.Order]{}, err
	}
	var rows []int
	for i := from; i < len(n) && len(rows) < int(q.Fetch()); i++ {
		rows = append(rows, i+1)
	}
	page, err := paging.NewCursorPage(q, rows, func(i int) int { return i })
	return paging.MapCursorPage(page, func(i int) orders.Order { return orders.Order{Name: n[i-1]} }), err
}

func (names) OrdersByName(context.Context, paging.NumberQuery) (paging.NumberPage[orders.Order], error) {
	return paging.NumberPage[orders.Order]{}, nil
}

func TestSecretOrders(t *testing.T) {
	var all names
	var want, got []string
	for i := range 20 {
		name := strconv.Itoa(i)
		all, want = append(all, "secret", name, "secret"), append(want, name)
	}
	s := NewService(Ports{Store: all})
	q := paging.CursorQuery{Limit: 8}
	for {
		p, err := s.Orders(t.Context(), q)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range p.Items {
			got = append(got, o.Name)
		}
		if p.NextCursor == "" {
			break
		}
		q.Cursor = p.NextCursor
	}
	if !slices.Equal(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
}
`)
	write(p.storeDir("orders", "schema", "00001_init.sql"), `-- +goose Up
CREATE TABLE orders (id uuid PRIMARY KEY, created_at timestamptz NOT NULL, name text NOT NULL);
CREATE INDEX ON orders (created_at DESC, id DESC);
`)
	write(p.storeDir("orders", "queries", "orders.sql"), `-- name: AddOrder :exec
INSERT INTO orders (id, created_at, name) VALUES ($1, $2, $3);

`+strings.Join(shown["sql"], "\n\n")+"\n")
	dir := p.moduleFile("orders", "internal", "adapter", "store")
	write(filepath.Join(dir, "lists.go"), `package store

import (
	"context"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/acme/shop/internal/kernel/paging"
	"github.com/acme/shop/internal/modules/orders"
	"github.com/acme/shop/internal/modules/orders/internal/adapter/store/sqlcdb"
)

`+shown["go"][1]+"\n\n"+shown["go"][3]+`

func orderOf(o sqlcdb.Order) orders.Order { return orders.Order{ID: o.ID, Name: o.Name} }
`)
	write(filepath.Join(dir, "lists_test.go"), `package store

import (
	"fmt"
	"slices"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/acme/shop/internal/kernel/paging"
	"github.com/acme/shop/internal/modules/orders/internal/adapter/store/sqlcdb"
	"github.com/acme/shop/internal/platform/postgres/postgrestest"
)

func TestEveryOrderOnce(t *testing.T) {
	ctx := t.Context()
	s := New(postgrestest.New(t, "orders", Migrations()))
	start := time.Now().Truncate(time.Microsecond)
	add := func(at time.Time, name string) {
		if err := queries(ctx, s.db).AddOrder(ctx, sqlcdb.AddOrderParams{ID: uuid.New(), CreatedAt: pgtype.Timestamptz{Time: at, Valid: true}, Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	// Five at each time, and of each name: the ID decides.
	var want []string
	for i := range 23 {
		name := fmt.Sprintf("order %d", i/5)
		add(start.Add(-time.Duration(i/5)*time.Minute), name)
		want = append(want, name)
	}
	var got []string
	seen := map[uuid.UUID]bool{}
	q := paging.CursorQuery{Limit: 4}
	for {
		p, err := s.Orders(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range p.Items {
			got, seen[o.ID] = append(got, o.Name), true
		}
		if p.NextCursor == "" {
			break
		}
		q.Cursor = p.NextCursor
		add(start.Add(time.Hour), "added meanwhile")
	}
	if !slices.Equal(got, want) || len(seen) != 23 {
		t.Errorf("by cursor: %d orders, %v", len(seen), got)
	}

	got, seen = nil, map[uuid.UUID]bool{}
	for page := 1; ; page++ {
		p, err := s.OrdersByName(ctx, paging.NumberQuery{Page: page, Size: 4})
		if err != nil {
			t.Fatal(err)
		}
		if p.Total != 28 || p.Page != page || p.Size != 4 {
			t.Fatalf("page %d: %+v", page, p)
		}
		if len(p.Items) == 0 {
			break
		}
		for _, o := range p.Items {
			got, seen[o.ID] = append(got, o.Name), true
		}
	}
	if len(seen) != 28 || len(got) != 28 || !slices.IsSorted(got) {
		t.Errorf("by number: %d orders, %v", len(seen), got)
	}
}
`)
	api := p.moduleFile("orders", "internal", "adapter", "httpapi")
	write(filepath.Join(api, "httpapi.go"), `// Package httpapi serves the orders module's contract over HTTP/JSON.
package httpapi

import (
	"log/slog"
	"net/http"

	"github.com/acme/shop/internal/kernel/paging"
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
	mux.HandleFunc("GET /orders", h.orders)
}

`+shown["go"][0]+`

type order struct {
	Name string `+"`json:\"name\"`"+`
}

func orderJSON(o orders.Order) order { return order{o.Name} }
`)
	write(p.file("internal", "root", "orders_test.go"), `package root_test

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/shop/internal/root"
)

func TestOrdersList(t *testing.T) {
	h, closeAll, err := root.NewHandler(t.Context(), root.ConfigForTest(t), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeAll)
	for query, want := range map[string]string{
		"":            "200 {\"items\":[]}",
		"?limit=101":  "\"pointer\":\"/limit\",\"code\":\"too_large\"",
		"?cursor=abc": "\"pointer\":\"/cursor\",\"code\":\"invalid_cursor\"",
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/orders"+query, nil))
		body, err := io.ReadAll(w.Body)
		if err != nil {
			t.Fatal(err)
		}
		got := strings.TrimSpace(http.StatusText(w.Code) + " " + string(body))
		got = strings.Replace(got, "OK ", "200 ", 1)
		if !strings.Contains(got, want) || (strings.HasPrefix(want, "2") != (w.Code == 200)) {
			t.Errorf("GET /orders%s: %d %s, want %s", query, w.Code, got, want)
		}
	}
}
`)
	must(p.sync())
	codes, err := os.ReadFile(p.file("api", "errors.yaml"))
	must(err)
	if !strings.Contains(string(codes), "invalid_cursor") {
		t.Error("api/errors.yaml does not list invalid_cursor")
	}
	goCmd(t, p.root, "vet", "./...")
	goCmd(t, p.root, "test", "-count=1", "./internal/modules/orders/...", "./internal/root", "./internal/archtest")
	checkRules(t, p.root)
}

// TestOwnPagingPackage: a project that had a kernel package of the name of
// one the scaffold now has keeps it, and is told to rename it.
func TestOwnPagingPackage(t *testing.T) {
	p := newProject(t)
	dir := p.file("internal", "kernel", "paging")
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	own := filepath.Join(dir, "cursor.go")
	if err := os.WriteFile(own, []byte("package paging\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, p.root)
	if err := p.sync(); err == nil || !strings.Contains(err.Error(), "internal/kernel/paging is a package of yours") {
		t.Errorf("sync over the project's own package: %v", err)
	}
	if after := snapshot(t, p.root); len(after) != len(before) {
		t.Error("the sync that stopped wrote files")
	}
	if err := os.Rename(dir, p.file("internal", "kernel", "pages")); err != nil {
		t.Fatal(err)
	}
	if err := p.sync(); err != nil {
		t.Errorf("sync once it is renamed: %v", err)
	}
}
