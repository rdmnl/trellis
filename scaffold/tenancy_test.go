package main

import (
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestOverlayConstraints: an overlay file's only build constraint is
// tenancy or !tenancy, on its first line, followed by a blank line: the
// form writeOverlay reads and removes. No file names a field or variable
// tenant followed by an exported name (r.tenant.String()), which
// renameTenant would take for the kernel package.
func TestOverlayConstraints(t *testing.T) {
	notPackage := regexp.MustCompile(`[\w)\]]\.tenant(test)?\.[A-Z]`)
	err := fs.WalkDir(overlay, "overlay", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		src, err := overlay.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(src), "//go:build") && buildConstraint.Find(src) == nil {
			t.Errorf("%s: a build constraint writeOverlay does not know; use //go:build tenancy or !tenancy, then a blank line, first", path)
		}
		if loc := notPackage.FindIndex(src); loc != nil {
			t.Errorf("%s: %s: renameTenant renames it as the kernel package; name the value otherwise", path, src[loc[0]:loc[1]])
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRenameTenant(t *testing.T) {
	for _, c := range []struct{ rel, src, wantRel, wantSrc string }{
		{"internal/kernel/tenant/tenancy_gen.go", "package tenant\n\n// With is tenant.With.\n",
			"internal/kernel/workspace/tenancy_gen.go", "package workspace\n\n// With is workspace.With.\n"},
		{"internal/kernel/tenant/tenancy_gen_test.go", "package tenant_test\n",
			"internal/kernel/workspace/tenancy_gen_test.go", "package workspace_test\n"},
		{"internal/kernel/tenant/tenanttest/tenanttest_gen.go",
			"package tenanttest\n\nimport \"x/internal/kernel/tenant\"\n\nvar _ = tenant.With\n",
			"internal/kernel/workspace/workspacetest/workspacetest_gen.go",
			"package workspacetest\n\nimport \"x/internal/kernel/workspace\"\n\nvar _ = workspace.With\n"},
		{"internal/platform/postgres/tenancy_gen.go",
			"import (\n\t\"x/internal/kernel/tenant\"\n\t\"x/internal/kernel/tenant/tenanttest\"\n)\n// the tenant. tenant.Name, tenanttest.With, a tenant's rows, tenant_id\n",
			"internal/platform/postgres/tenancy_gen.go",
			"import (\n\t\"x/internal/kernel/workspace\"\n\t\"x/internal/kernel/workspace/workspacetest\"\n)\n// the tenant. workspace.Name, workspacetest.With, a tenant's rows, tenant_id\n"},
		{"internal/platform/auth/auth_gen.go", "// tenant.Name is not imported here\n",
			"internal/platform/auth/auth_gen.go", "// tenant.Name is not imported here\n"},
	} {
		rel, src := renameTenant("workspace", c.rel, []byte(c.src))
		if rel != c.wantRel || string(src) != c.wantSrc {
			t.Errorf("renameTenant(%s) = %s\n%s\nwant %s\n%s", c.rel, rel, src, c.wantRel, c.wantSrc)
		}
	}
}

// TestTenancy enables tenancy, as workspace, on a project with postgres
// and auth: a module's documents belong to a workspace, its registry of
// workspaces to none. The project builds, its tests pass (each workspace
// sees only its documents, in the store and over HTTP), and it passes every
// rule. The module is the registry of workspaces, and has a per-tenant job.
// Module code setting the workspace or leaving its role, in SQL files or
// Go, and a table of no workspace that is not declared fail.
func TestTenancy(t *testing.T) {
	// The platform's own tests too, as the project has them: renamed to its
	// word for a tenant, in their tenancy variants.
	t.Setenv("SCAFFOLD_PLATFORM_TESTS", "1")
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
	refused := func(what string, err error, want string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want an error saying %q", what, err, want)
		}
	}
	refused("enable tenancy without postgres", p.enableTenancy("workspace"), "enable postgres")
	must(p.enable("postgres"))
	must(p.newModule("docs"))
	must(p.addAdapter("docs", "store"))
	refused("enable tenancy without auth", p.enableTenancy("workspace"), "enable auth")
	must(p.enable("auth"))
	if !exists(p.file("internal", "platform", "postgres", "notenancy_gen.go")) {
		t.Error("a project without tenancy lacks postgres's notenancy_gen.go")
	}
	for name, want := range map[string]string{
		"Workspace": "lower-case", "docs": "a module's", "context": "reserved", "auth": "reserved", "work-space": "lower-case",
	} {
		refused("tenant name "+name, p.enableTenancy(name), want)
	}
	refused("enable tenancy without a name", p.enable("tenancy"), "<name>")

	must(p.enableTenancy("workspace"))
	refused("enable tenancy twice", p.enableTenancy("org"), "already enabled, as workspace")
	refused("a module named like the tenant", p.newModule("workspace"), "word for a tenant")
	for _, f := range []string{"internal/kernel/workspace/tenancy_gen.go", "internal/kernel/workspace/name_gen.go",
		"internal/kernel/workspace/workspacetest/workspacetest_gen.go", "internal/platform/postgres/tenancy_gen.go",
		"internal/platform/jobqueue/tenancy_gen.go", "internal/platform/auth/tenancy_gen.go",
		"internal/platform/auth/authtest/tenancy_gen.go", "internal/modules/docs/internal/adapter/store/global.go"} {
		if !exists(p.file(filepath.FromSlash(f))) {
			t.Errorf("enable tenancy did not write %s", f)
		}
	}
	for _, f := range []string{"internal/kernel/tenant", "internal/platform/postgres/notenancy_gen.go", "internal/platform/auth/notenancy_gen.go"} {
		if exists(p.file(filepath.FromSlash(f))) {
			t.Errorf("enable tenancy left %s", f)
		}
	}
	env, err := p.envFile()
	must(err)
	if !strings.Contains(env, "# AUTH_TENANT_CLAIM=workspace_id") {
		t.Errorf("scaffold env does not list AUTH_TENANT_CLAIM:\n%s", env)
	}
	must(p.addScope("docs", "read"))
	must(p.addAdapter("docs", "httpapi"))

	// The module: documents of a workspace, and the registry of workspaces.
	store := p.moduleFile("docs", "internal", "adapter", "store")
	write(filepath.Join(store, "schema", "00002_docs.sql"), `-- +goose Up
CREATE TABLE docs (id uuid NOT NULL, workspace_id uuid NOT NULL, title text NOT NULL, PRIMARY KEY (workspace_id, id));
CREATE TABLE workspaces (id uuid PRIMARY KEY, name text NOT NULL);
-- An account's memberships, listed across workspaces by account.
CREATE TABLE members (account text NOT NULL, workspace_id uuid NOT NULL, PRIMARY KEY (account, workspace_id));

-- +goose Down
DROP TABLE members;
DROP TABLE workspaces;
DROP TABLE docs;
`)
	write(filepath.Join(store, "queries", "docs.sql"), `-- name: AddDoc :exec
INSERT INTO docs (id, workspace_id, title) VALUES ($1, $2, $3);

-- name: ListDocs :many
SELECT title FROM docs ORDER BY title;

-- name: ListWorkspaces :many
SELECT id FROM workspaces WHERE id > $1 ORDER BY id LIMIT $2;
`)
	write(filepath.Join(store, "global.go"), `package store

// GlobalTables are the docs module's tables that belong to no workspace.
func GlobalTables() map[string]string {
	return map[string]string{"workspaces": "the registry of workspaces, listed before one is chosen"}
}

// CrossTenantTables are the docs module's tables whose rows each name a
// workspace, read across workspaces.
func CrossTenantTables() map[string]string {
	return map[string]string{"members": "an account's memberships, listed across workspaces when it signs in"}
}
`)
	write(filepath.Join(store, "store.go"), `// Package store implements the docs module's Store port on PostgreSQL.
package store

import (
	"context"
	"uuid"

	"github.com/acme/shop/internal/modules/docs/internal/adapter/store/sqlcdb"
	"github.com/acme/shop/internal/modules/docs/internal/app"
	"github.com/acme/shop/internal/platform/postgres"
)

// Store is the docs module's app.Store on PostgreSQL.
type Store struct {
	db *postgres.DB
}

var _ app.Store = (*Store)(nil)

// New returns the Store on db, the module's handle on the pool.
func New(db *postgres.DB) *Store {
	return &Store{db: db}
}

// Add stores a document of workspace ws.
func (s *Store) Add(ctx context.Context, ws uuid.UUID, title string) error {
	return queries(ctx, s.db).AddDoc(ctx, sqlcdb.AddDocParams{ID: uuid.NewV7(), WorkspaceID: ws, Title: title})
}

// List returns the titles of the documents ctx's workspace sees.
func (s *Store) List(ctx context.Context) ([]string, error) {
	return queries(ctx, s.db).ListDocs(ctx)
}

// Workspaces lists the workspaces after after, at most limit, in ID order.
func (s *Store) Workspaces(ctx context.Context, after uuid.UUID, limit int) ([]uuid.UUID, error) {
	return queries(ctx, s.db).ListWorkspaces(ctx, sqlcdb.ListWorkspacesParams{ID: after, Limit: int32(limit)})
}
`)
	write(filepath.Join(store, "store_test.go"), `package store

import (
	"slices"
	"testing"
	"uuid"

	"github.com/acme/shop/internal/kernel/workspace/workspacetest"
	"github.com/acme/shop/internal/platform/postgres/postgrestest"
)

func TestEachWorkspaceSeesItsDocs(t *testing.T) {
	s := New(postgrestest.New(t, "docs", Migrations(), postgrestest.Global(GlobalTables()), postgrestest.CrossTenant(CrossTenantTables())))
	a, b := uuid.NewV7(), uuid.NewV7()
	inA, inB := workspacetest.With(t.Context(), a), workspacetest.With(t.Context(), b)
	if err := s.Add(inA, a, "plan"); err != nil {
		t.Fatal(err)
	}
	if err := s.Add(inB, b, "budget"); err != nil {
		t.Fatal(err)
	}
	if err := s.Add(inA, b, "smuggled"); err == nil {
		t.Error("a query in workspace A wrote a document of B")
	}
	got, err := s.List(inA)
	if err != nil || !slices.Equal(got, []string{"plan"}) {
		t.Errorf("A sees %q, %v", got, err)
	}
	got, err = s.List(inB)
	if err != nil || !slices.Equal(got, []string{"budget"}) {
		t.Errorf("B sees %q, %v", got, err)
	}
	got, err = s.List(t.Context())
	if err != nil || len(got) != 0 {
		t.Errorf("no workspace sees %q, %v", got, err)
	}
}
`)
	app := p.moduleFile("docs", "internal", "app")
	write(filepath.Join(app, "ports.go"), `package app

import (
	"context"
	"uuid"
)

// Store keeps the docs module's data. The store adapter implements it.
type Store interface {
	Add(ctx context.Context, ws uuid.UUID, title string) error
	List(ctx context.Context) ([]string, error)
	Workspaces(ctx context.Context, after uuid.UUID, limit int) ([]uuid.UUID, error)
}
`)
	write(filepath.Join(app, "docs.go"), `package app

import (
	"context"

	"github.com/acme/shop/internal/kernel/workspace"
	"github.com/acme/shop/internal/modules/docs"
)

// Add adds a document to the caller's workspace.
func (s *Service) Add(ctx context.Context, title string) error {
	ws, ok := workspace.From(ctx)
	if !ok {
		return docs.ErrNoWorkspace
	}
	return s.ports.Store.Add(ctx, ws, title)
}

// List lists the documents of the caller's workspace.
func (s *Service) List(ctx context.Context) ([]string, error) {
	return s.ports.Store.List(ctx)
}
`)
	write(p.moduleFile("docs", "docs.go"), `// Package docs is the contract of the docs module.
package docs

import (
	"context"
	"errors"
)

// ErrNoWorkspace is returned when a request is for no workspace.
var ErrNoWorkspace = errors.New("docs: no workspace")

// Service is what the docs module does for others.
type Service interface {
	// Add adds a document to the caller's workspace.
	Add(ctx context.Context, title string) error
	// List lists the documents of the caller's workspace.
	List(ctx context.Context) ([]string, error)
}
`)
	api := p.moduleFile("docs", "internal", "adapter", "httpapi")
	write(filepath.Join(api, "httpapi.go"), `// Package httpapi serves the docs module's contract over HTTP/JSON.
package httpapi

import (
	"log/slog"
	"net/http"

	"github.com/acme/shop/internal/modules/docs"
	"github.com/acme/shop/internal/platform/auth"
	"github.com/acme/shop/internal/platform/httpjson"
)

// Handler serves the docs module's endpoints.
type Handler struct {
	svc    docs.Service
	logger *slog.Logger
}

// New returns a Handler serving svc.
func New(svc docs.Service, logger *slog.Logger) *Handler {
	return &Handler{svc: svc, logger: logger}
}

// Register adds the module's routes to mux.
func (h *Handler) Register(mux *http.ServeMux) {
	mux.Handle("GET /docs", auth.Required(http.HandlerFunc(h.list)))
	mux.Handle("GET /workspaces/{workspace_id}/docs", auth.InTenant(http.HandlerFunc(h.listIn), "workspace_id", docs.ScopeRead))
}

func (h *Handler) listIn(w http.ResponseWriter, r *http.Request) {
	titles, err := h.svc.List(r.Context())
	if err != nil {
		httpjson.ServerError(w, r, h.logger, err)
		return
	}
	httpjson.Write(w, r, http.StatusOK, titles)
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := auth.RequireTenant(w, r, docs.ScopeRead); !ok {
		return
	}
	titles, err := h.svc.List(r.Context())
	if err != nil {
		httpjson.ServerError(w, r, h.logger, err)
		return
	}
	httpjson.Write(w, r, http.StatusOK, titles)
}
`)
	// The registry, and a job run in every workspace.
	refused("a per-tenant job without a registry", p.addJob("docs", "Sweep", "", true), "scaffold tenants")
	refused("a registry of no module", p.setTenantRegistry("nothing"), "no module nothing")
	must(p.setTenantRegistry("docs"))
	refused("the registry twice", p.setTenantRegistry("docs"), "already lists")
	contract, err := os.ReadFile(p.moduleFile("docs", "docs.go"))
	must(err)
	if !strings.Contains(string(contract), "Tenants(ctx context.Context, after uuid.UUID, limit int) ([]uuid.UUID, error)") {
		t.Errorf("scaffold tenants did not add Tenants to the contract:\n%s", contract)
	}
	must(p.addJob("docs", "Sweep", "1h", true))
	events, err := os.ReadFile(p.moduleFile("docs", "events.go"))
	must(err)
	for _, ev := range []string{"type WorkspaceAdded struct", "type WorkspaceRemoved struct"} {
		if !strings.Contains(string(events), ev) {
			t.Errorf("scaffold tenants did not declare %s:\n%s", ev, events)
		}
	}
	// Another module's per-tenant job keeps its own list of workspaces,
	// from the registry's events: no call edge, so it may sit below it.
	must(p.newModule("reports"))
	must(p.addJob("reports", "Tally", "", true))
	// Tickets: reports, not the registry, brings work back to a workspace
	// through a ticket it sealed there, with no Restricted entry.
	refused("tickets of no module", p.addTickets("nothing"), "no module nothing")
	// As a command run on its own does: a project opened afresh knows its
	// tenancy before any sync.
	fresh, err := openProject(p.root)
	must(err)
	must(fresh.addTickets("reports"))
	refused("tickets twice", p.addTickets("reports"), "already seals tickets")
	reportsApp := p.moduleFile("reports", "internal", "app")
	write(filepath.Join(reportsApp, "tickets.go"), `package app

// ticketReport brings a reader back to a shared report.
const ticketReport = "report"
`)
	write(filepath.Join(reportsApp, "share.go"), `package app

import (
	"context"
	"errors"
	"time"
	"uuid"

	"github.com/acme/shop/internal/kernel/ticketerr"
	"github.com/acme/shop/internal/kernel/workspace"
)

// Share returns a ticket bringing a reader back to report name of the
// context's workspace, for an hour.
func (s *Service) Share(ctx context.Context, name string) (string, error) {
	return s.ports.Tickets.Seal(ctx, ticketReport, []byte(name), time.Hour)
}

// Shared returns the workspace and the report ticket names.
func (s *Service) Shared(ctx context.Context, ticket string) (uuid.UUID, string, error) {
	ctx, name, err := s.ports.Tickets.Open(ctx, ticketReport, ticket)
	if err != nil {
		return uuid.Nil(), "", err
	}
	ws, _ := workspace.From(ctx)
	return ws, string(name), nil
}

// Expired reports whether err, from Shared, is a ticket that has expired,
// for which the reader asks a fresh one.
func Expired(err error) bool {
	return errors.Is(err, ticketerr.ErrExpired)
}
`)
	write(filepath.Join(reportsApp, "share_test.go"), `package app

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"
	"uuid"

	"github.com/acme/shop/internal/kernel/ticketerr"
	"github.com/acme/shop/internal/kernel/workspace/workspacetest"
	"github.com/acme/shop/internal/platform/ticket/tickettest"
)

func TestShare(t *testing.T) {
	s := NewService(Ports{Tickets: tickettest.For(t, "reports")})
	ws := uuid.NewV7()
	ticket, err := s.Share(workspacetest.With(t.Context(), ws), "q3")
	if err != nil {
		t.Fatal(err)
	}
	got, name, err := s.Shared(t.Context(), ticket)
	if err != nil || got != ws || name != "q3" {
		t.Errorf("Shared = %v, %q, %v", got, name, err)
	}
	if _, err := s.Share(t.Context(), "q3"); err == nil {
		t.Error("a ticket sealed in no workspace")
	}
	if _, _, err := s.Shared(t.Context(), ticket+"x"); !errors.Is(err, ticketerr.ErrInvalid) || Expired(err) {
		t.Errorf("a changed ticket: %v, want ticketerr.ErrInvalid", err)
	}
	synctest.Test(t, func(t *testing.T) {
		ticket, err := s.Share(workspacetest.With(t.Context(), ws), "q3")
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Hour)
		if _, _, err := s.Shared(t.Context(), ticket); !Expired(err) {
			t.Errorf("a ticket two hours on: %v, want ticketerr.ErrExpired", err)
		}
	})
}
`)
	// A job unique while queued, or for a period, is unique in its workspace.
	write(filepath.Join(reportsApp, "options.go"), "package app\n\n// TallyUniqueWhileQueued queues no Tally beside one waiting.\nconst TallyUniqueWhileQueued = true\n")
	must(p.sync())
	whileQueued, err := os.ReadFile(p.moduleFile("reports", "internal", "adapter", "jobs", "jobs_gen.go"))
	must(err)
	if want := "j.queue.InsertUnlessWaiting(ctx, tallyArgs{Job: job, Tenant: tenantOf(ctx)})"; !strings.Contains(string(whileQueued), want) {
		t.Errorf("the reports jobs adapter lacks %q:\n%s", want, whileQueued)
	}
	write(filepath.Join(reportsApp, "options.go"), "package app\n\nimport \"time\"\n\n// TallyUniqueFor queues one Tally a minute per workspace.\nconst TallyUniqueFor = time.Minute\n\n// TallyDelayed lets Tally be queued for later.\nconst TallyDelayed = true\n")
	must(p.sync())
	reportsJobs, err := os.ReadFile(p.moduleFile("reports", "internal", "adapter", "jobs", "jobs_gen.go"))
	must(err)
	for _, want := range []string{"tallyArgs{Job: job, Tenant: tenantOf(ctx)}", "func tenantOf(ctx context.Context) string {", "workspace.From(ctx)"} {
		if !strings.Contains(string(reportsJobs), want) {
			t.Errorf("the reports jobs adapter lacks %q:\n%s", want, reportsJobs)
		}
	}
	reportsAsm, err := os.ReadFile(p.moduleFile("reports", "assembly", "assembly_gen.go"))
	must(err)
	if !strings.Contains(string(reportsAsm), "Tickets: res.Tickets,") {
		t.Errorf("the reports assembly does not give its app its tickets:\n%s", reportsAsm)
	}
	env, err = p.envFile()
	must(err)
	if !strings.Contains(env, "\nTICKET_KEYS=") {
		t.Errorf("scaffold env does not list TICKET_KEYS as required:\n%s", env)
	}
	reportsAsm, err = os.ReadFile(p.moduleFile("reports", "assembly", "assembly_gen.go"))
	must(err)
	if strings.Contains(string(reportsAsm), "docs.Service") || !strings.Contains(string(reportsAsm), "jobs.Register(queue, svc, res.Bus)") {
		t.Errorf("the reports assembly calls the registry, or does not subscribe its jobs:\n%s", reportsAsm)
	}
	migrate, err := os.ReadFile(p.file("internal", "root", "migrate_gen.go"))
	must(err)
	for _, want := range []string{`CrossTenant: docsassembly.CrossTenantTables()`, `postgres.PrepareTenantList(ctx, logins, m)`, `[]string{"reports"}`} {
		if !strings.Contains(string(migrate), want) {
			t.Errorf("migrate_gen.go lacks %s:\n%s", want, migrate)
		}
	}
	modules, err := os.ReadFile(p.file("internal", "root", "modules_gen.go"))
	must(err)
	if want := "jobqueue.KeepTenants(ctx, reportsDB, docsMod.Tenants, logger)"; !strings.Contains(string(modules), want) {
		t.Errorf("modules_gen.go lacks %s:\n%s", want, modules)
	}
	stub := exec.Command("go", "test", "-count=1", "./internal/modules/docs/internal/app")
	stub.Dir = p.root
	stub.Env = append(os.Environ(), "GOWORK=off")
	if out, err := stub.CombinedOutput(); err == nil || !strings.Contains(string(out), "is the stub scaffold tenants wrote") {
		t.Errorf("the app's tests pass with the Tenants stub: %v\n%s", err, out)
	}
	write(filepath.Join(app, "tenants.go"), `package app

import (
	"context"
	"uuid"
)

// Tenants lists the workspaces work runs for, from the store's registry.
func (s *Service) Tenants(ctx context.Context, after uuid.UUID, limit int) ([]uuid.UUID, error) {
	return s.ports.Store.Workspaces(ctx, after, limit)
}
`)
	write(filepath.Join(app, "tenants_test.go"), `package app

import (
	"context"
	"slices"
	"testing"
	"uuid"
)

type registry []uuid.UUID

func (registry) Add(context.Context, uuid.UUID, string) error {
	return nil
}

func (registry) List(context.Context) ([]string, error) {
	return nil, nil
}

func (r registry) Workspaces(_ context.Context, after uuid.UUID, limit int) ([]uuid.UUID, error) {
	var out []uuid.UUID
	for _, id := range r {
		if id.Compare(after) > 0 && len(out) < limit {
			out = append(out, id)
		}
	}
	return out, nil
}

func TestTenants(t *testing.T) {
	ids := registry{uuid.NewV7(), uuid.NewV7(), uuid.NewV7()}
	s := NewService(Ports{Store: ids})
	got, err := s.Tenants(t.Context(), ids[0], 10)
	if err != nil || !slices.Equal(got, []uuid.UUID(ids[1:])) {
		t.Errorf("Tenants after the first = %v, %v", got, err)
	}
}
`)
	write(filepath.Join(api, "httpapi_test.go"), `package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"uuid"

	"github.com/acme/shop/internal/kernel/workspace"
	"github.com/acme/shop/internal/modules/docs"
	"github.com/acme/shop/internal/modules/docs/internal/app"
	"github.com/acme/shop/internal/platform/auth/authtest"
)

// memStore keeps documents by workspace, as the database shows them.
type memStore map[uuid.UUID][]string

func (m memStore) Add(_ context.Context, ws uuid.UUID, title string) error {
	m[ws] = append(m[ws], title)
	return nil
}

func (m memStore) List(ctx context.Context) ([]string, error) {
	ws, _ := workspace.From(ctx)
	return m[ws], nil
}

func (m memStore) Workspaces(context.Context, uuid.UUID, int) ([]uuid.UUID, error) { return nil, nil }

func TestEachWorkspaceSeesItsDocs(t *testing.T) {
	a, b := uuid.NewV7(), uuid.NewV7()
	iss := authtest.New(t)
	mux := http.NewServeMux()
	New(app.NewService(app.Ports{Store: memStore{a: {"plan"}, b: {"budget"}}}), slog.New(slog.DiscardHandler)).Register(mux)
	srv := httptest.NewServer(iss.Handler(t, mux))
	t.Cleanup(srv.Close)
	for _, c := range []struct {
		path   string
		token  string
		status int
	}{
		{"/docs", iss.TokenIn(t, a, "ada", docs.ScopeRead), 200},
		{"/docs", iss.Token(t, "ada", docs.ScopeRead), 403},
		{"/docs", iss.TokenIn(t, a, "ada"), 403},
		{"/docs", "", 401},
		{"/workspaces/" + a.String() + "/docs", iss.TokenIn(t, a, "ada", docs.ScopeRead), 200},
		{"/workspaces/" + b.String() + "/docs", iss.TokenIn(t, a, "ada", docs.ScopeRead), 403},
		{"/workspaces/" + a.String() + "/docs", iss.TokenIn(t, a, "ada"), 403},
	} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+c.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if c.token != "" {
			req.Header.Set("Authorization", "Bearer "+c.token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != c.status {
			t.Errorf("GET %s: %d, want %d", c.path, resp.StatusCode, c.status)
		}
	}
}
`)
	// The registry enters the workspaces it lists: its app may set one.
	write(filepath.Join(app, "elsewhere.go"), `package app

import (
	"context"
	"uuid"

	"github.com/acme/shop/internal/kernel/workspace"
)

// Elsewhere lists the documents of workspace id.
func (s *Service) Elsewhere(ctx context.Context, id uuid.UUID) ([]string, error) {
	return s.ports.Store.List(workspace.With(ctx, id))
}
`)
	must(p.sync())
	before := snapshot(t, p.root)
	must(p.sync())
	if after := snapshot(t, p.root); !maps.Equal(before, after) {
		t.Error("a second sync changed files")
	}
	goCmd(t, p.root, "build", "./...")
	goCmd(t, p.root, "vet", "./...")
	goCmd(t, p.root, "test", "-count=1", "./...")
	checkRules(t, p.root)

	// What tenancy refuses.
	archtestFails := func(what, want string) {
		t.Helper()
		cmd := exec.Command("go", "test", "-count=1", "./internal/archtest")
		cmd.Dir = p.root
		cmd.Env = append(os.Environ(), "GOWORK=off")
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), want) {
			t.Errorf("archtest with %s: %v, want a finding %q\n%s", what, err, want, out)
		}
	}
	// Another module's app may not.
	write(filepath.Join(reportsApp, "elsewhere.go"), `package app

import (
	"context"
	"uuid"

	"github.com/acme/shop/internal/kernel/workspace"
)

// Elsewhere returns ctx for workspace id.
func Elsewhere(ctx context.Context, id uuid.UUID) context.Context {
	return workspace.With(ctx, id)
}
`)
	archtestFails("an app choosing the workspace", "internal/kernel/workspace.With")
	must(os.Remove(filepath.Join(reportsApp, "elsewhere.go")))
	for name, text := range map[string]string{
		"every workspace switched on": `const everyone = "SELECT set_config('app.workspace_' || 'all', 'on', false)"`,
		"the role left, in a test":    `const leave = "reset " + "ROLE"`,
		"the role set as a setting":   `const become = "SET role = 'postgres'"`,
		"the workspace read":          "const mine = `SELECT current_setting('app.workspace_id')`",
	} {
		file := filepath.Join(app, "sql_test.go")
		if strings.Contains(name, "the workspace read") {
			file = filepath.Join(store, "sql.go")
		}
		pkg := "app"
		if strings.HasSuffix(file, "sql.go") {
			pkg = "store"
		}
		write(file, "package "+pkg+"\n\n"+text+"\n\nvar _ = "+strings.Fields(text)[1]+"\n")
		archtestFails(name, "scaffold-postgres")
		must(os.Remove(file))
	}
	// A column named role, which an UPDATE sets, is not the connection's.
	write(filepath.Join(app, "docs_test.go"), "package app\n\nconst promote = `UPDATE memberships SET role = $1 WHERE account = $2`\n\nvar _ = promote\n")
	goCmd(t, p.root, "test", "-count=1", "./internal/archtest")
	must(os.Remove(filepath.Join(app, "docs_test.go")))

	schema := filepath.Join(store, "schema")
	for name, sql := range map[string]string{
		"a query setting the workspace": "-- +goose Up\nSELECT set_config('app.workspace_id', '', false);\n",
		"SET of the all flag":           "-- +goose Up\nSET LOCAL app.workspace_all = 'on';\n",
		"a policy of the module's own":  "-- +goose Up\nCREATE POLICY mine ON docs USING (true);\n",
		"a setting read":                "-- +goose Up\nSELECT current_setting('app.workspace_id');\n",
		"row level security turned off": "-- +goose Up\nALTER TABLE docs DISABLE ROW LEVEL SECURITY;\n",
	} {
		bad := filepath.Join(schema, "00003_bad.sql")
		write(bad, sql)
		if err := p.sync(); err == nil {
			t.Errorf("sync accepted %s", name)
		}
		must(os.Remove(bad))
	}

	// A table of no workspace, not declared global: migrating stops, in the
	// store's tests as in cmd/migrate.
	write(filepath.Join(schema, "00003_notes.sql"), "-- +goose Up\nCREATE TABLE notes (id uuid PRIMARY KEY);\n")
	must(p.sync())
	cmd := exec.Command("go", "test", "-count=1", "./internal/modules/docs/internal/adapter/store")
	cmd.Dir = p.root
	cmd.Env = append(os.Environ(), "GOWORK=off")
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "table notes has no workspace_id column") {
		t.Errorf("store tests with an undeclared table: %v\n%s", err, out)
	}
}

// TestTenantNameStandIn: the overlay's kernel package has the name_gen.go
// sync writes for a service calling its tenants tenant.
func TestTenantNameStandIn(t *testing.T) {
	want, err := render("name_gen.go", genHeader+tmplTenantName, data{Tenant: "tenant"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join("overlay", "base", "internal", "kernel", "tenant", "name_gen.go"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Errorf("the overlay's name_gen.go is not what sync generates:\n%s\nwant\n%s", got, want)
	}
}

// TestDeclaresFunc: a function and a variable holding one count alike.
func TestDeclaresFunc(t *testing.T) {
	for src, want := range map[string]bool{
		"func Global() map[string]string { return nil }":            true,
		"var Global = func() map[string]string { return nil }":      true,
		"type T struct{}\n\nfunc (T) Global() {}\n\nvar global = 1": false,
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "objects.go"), []byte("package objects\n\n"+src+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if got, err := declaresFunc(dir, "Global"); err != nil || got != want {
			t.Errorf("%s: %t, %v, want %t", src, got, err, want)
		}
	}
}
