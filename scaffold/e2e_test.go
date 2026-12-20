package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestEndToEnd builds a service with the installed scaffold binary
// (postgres, auth, tenancy), and runs its cmd/migrate and its service as
// production does: two logins on a real PostgreSQL, the service's with no
// rights of its own. It checks that the service refuses a superuser and
// the migrate login; that two workspaces are kept apart over HTTP, and a
// token for none is refused; that a second cmd/migrate changes nothing;
// and that a per-tenant job runs once in each workspace.
func TestEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("builds projects: run without -short")
	}
	bin := t.TempDir()
	install := exec.Command("go", "install", ".")
	install.Env = append(os.Environ(), "GOBIN="+bin, "GOWORK=off")
	if out, err := install.CombinedOutput(); err != nil {
		t.Fatalf("go install: %v\n%s", err, out)
	}
	dir := t.TempDir()
	env := append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod", "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	runIn := func(name string, args ...string) {
		t.Helper()
		if name == "scaffold" {
			name = filepath.Join(bin, name) // as installed by go install
		}
		cmd := exec.Command(name, args...)
		cmd.Dir, cmd.Env = dir, env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
		}
	}
	write := func(name, content string) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	patch := func(name, old, new string) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(b, []byte(old)) {
			t.Fatalf("%s has no %q:\n%s", name, old, b)
		}
		write(name, strings.Replace(string(b), old, new, 1))
	}

	write("go.mod", "module example.com/app\n\ngo 1.27.5\n")
	for _, args := range [][]string{
		{"init", "github.com/acme/shop", "shop"},
		{"enable", "postgres"}, {"enable", "auth"}, {"enable", "tenancy", "workspace"}, {"enable", "storage"}, {"enable", "openapi"},
		{"module", "docs"}, {"adapter", "docs", "store"}, {"adapter", "docs", "httpapi"}, {"adapter", "docs", "objects"},
		{"scope", "docs", "read"}, {"scope", "docs", "write"}, {"tenants", "docs"}, {"tenant-gate"},
		{"module", "reports"}, {"adapter", "reports", "store"}, {"job", "reports", "Tally", "1s", "--per-tenant"},
	} {
		runIn("scaffold", args...)
	}
	e2eDocs(write, patch)
	e2eReports(write, patch)
	write("api/openapi/shop.yaml", e2eSpec)
	runIn("scaffold", "sync")
	runIn("go", "build", "-o", bin, "./cmd/...")
	runIn("go", "test", "-count=1", "./internal/archtest")

	// The codes the service answers with, for its clients: the module's,
	// and the platform's for the capabilities it has.
	codes, err := os.ReadFile(filepath.Join(dir, "api", "errors.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"  title_required:\n    status: 422\n    kind: invalid\n    in: [problem]\n    by: [docs]\n    means: \"a document needs a title\"\n",
		"  title_taken:\n    status: 422\n    in: [field]\n    by: [docs]\n    means: \"the workspace has a document of that title already.\"\n",
		"  wrong_tenant:\n    status: 403\n", "  tenant_read_only:\n    status: 403\n", "  missing_scope:\n    status: 403\n", "  required:\n    status: 422\n    in: [field]\n",
	} {
		if !strings.Contains(string(codes), want) {
			t.Errorf("api/errors.yaml has no\n%s\n%s", want, codes)
		}
	}

	write("internal/e2e/e2e_test.go", e2eProjectTest)
	test := exec.Command("go", "test", "-count=1", "-v", "./internal/e2e/")
	test.Dir, test.Env = dir, env
	out, err := test.CombinedOutput()
	if err != nil {
		t.Fatalf("the project's end-to-end test: %v\n%s", err, out)
	}
	t.Logf("%s", out)
}

// e2eSpec is the API spec of TestEndToEnd's service: the docs module's
// routes.
const e2eSpec = `openapi: 3.1.1
info: {title: shop, version: 0.1.0}
paths:
  /docs:
    get:
      operationId: listDocs
      responses:
        200: {description: The workspace's documents' titles.}
        default: {$ref: "#/components/responses/Problem"}
    post:
      operationId: addDoc
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              additionalProperties: false
              required: [title]
              properties:
                title: {type: string, minLength: 1, maxLength: 200}
      responses:
        201: {description: Added.}
        default: {$ref: "#/components/responses/Problem"}
components:
  responses:
    Problem:
      description: A problem.
      content:
        application/problem+json:
          schema: {type: object}
`

// e2eProjectTest is the end-to-end test TestEndToEnd writes into the
// project, which runs it with the project's own postgrestest.
const e2eProjectTest = `// Package e2e_test runs the service as production does (scaffold's
// TestEndToEnd writes it).
package e2e_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/lestrrat-go/jwx/v4/jwa"
	"github.com/lestrrat-go/jwx/v4/jwt"

	"github.com/acme/shop/internal/platform/postgres/postgrestest"
	"github.com/acme/shop/internal/platform/storage/storagetest"
)

func TestEndToEnd(t *testing.T) {
	bin := t.TempDir()
	build := exec.Command("go", "build", "-o", bin, "./cmd/...")
	build.Dir = filepath.Join("..", "..")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	env := os.Environ()
	logins := postgrestest.Database(t)
	admin := postgrestest.Admin(t, logins)
	db, err := pgx.Connect(t.Context(), admin)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close(context.Background()) })
	query := func(sql string, args ...any) []string {
		t.Helper()
		rows, err := db.Query(t.Context(), sql, args...)
		if err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return got
	}
	migrate := func() {
		t.Helper()
		cmd := exec.Command(filepath.Join(bin, "migrate"))
		cmd.Env = append(slices.Clone(env), "MIGRATE_DATABASE_URL="+logins.Migrate, "DATABASE_URL="+logins.Service)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("cmd/migrate: %v\n%s", err, out)
		}
	}
	const policies = "SELECT format('%s.%s %s %s %s', schemaname, tablename, policyname, qual, with_check) FROM pg_policies ORDER BY 1"
	migrate()
	firstPolicies := query(policies)
	if len(firstPolicies) != 2 {
		t.Fatalf("after cmd/migrate: policies %q; want one per tenant table (docs, tallies)", firstPolicies)
	}
	a, b := uuid.NewV7(), uuid.NewV7()
	if _, err := db.Exec(t.Context(), "INSERT INTO docs.workspaces (id) VALUES ($1), ($2)", a, b); err != nil {
		t.Fatal(err)
	}
	migrate()
	if got := query(policies); !slices.Equal(got, firstPolicies) {
		t.Errorf("a second cmd/migrate changed the policies:\n%q\nwas\n%q", got, firstPolicies)
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	objectsURL := storagetest.URL(t)
	serviceEnv := func(databaseURL, addr string) []string {
		return append(slices.Clone(env), "DATABASE_URL="+databaseURL, "HTTP_ADDR="+addr, "STORAGE_URL="+objectsURL,
			"AUTH_ISSUER=https://issuer.test", "AUTH_AUDIENCE=shop", "AUTH_ALGORITHMS=ES256",
			"AUTH_PUBLIC_KEY="+string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pub})),
			"OTEL_SDK_DISABLED=true", "JOB_POLL_INTERVAL=200ms")
	}
	for login, want := range map[string]string{admin: "is a superuser", logins.Migrate: "is a migrate login"} {
		cmd := exec.Command(filepath.Join(bin, "shop"))
		cmd.Env = serviceEnv(login, freeAddr(t))
		out, err := runFor(cmd, 30*time.Second)
		if err == nil || !strings.Contains(string(out), want) {
			t.Errorf("the service on a login that %s: %v\n%s", want, err, out)
		}
	}

	addr := freeAddr(t)
	service := exec.Command(filepath.Join(bin, "shop"))
	service.Env = serviceEnv(logins.Service, addr)
	var serviceOut bytes.Buffer
	service.Stdout, service.Stderr = &serviceOut, &serviceOut
	if err := service.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := false
	stop := func() {
		if !stopped {
			stopped = true
			_ = service.Process.Signal(os.Interrupt)
			_ = service.Wait()
		}
	}
	t.Cleanup(func() {
		stop()
		if t.Failed() {
			t.Logf("the service's output:\n%s", serviceOut.String())
		}
	})
	base := "http://" + addr
	waitFor(t, 30*time.Second, "the service to answer /healthz", func() bool {
		resp, err := http.Get(base + "/healthz")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})
	// Every check of GET /readyz passes, the database's (through the pool,
	// as no module) among them.
	waitFor(t, 30*time.Second, "the service to answer /readyz", func() bool {
		resp, err := http.Get(base + "/readyz")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})

	token := func(ws *uuid.UUID) string {
		t.Helper()
		now := time.Now()
		tok := jwt.New()
		claims := map[string]any{"iss": "https://issuer.test", "aud": []string{"shop"}, "sub": "someone",
			"iat": now, "exp": now.Add(time.Hour), "scope": "docs:read docs:write"}
		if ws != nil {
			claims["workspace_id"] = ws.String()
		}
		for k, v := range claims {
			if err := tok.Set(k, v); err != nil {
				t.Fatal(err)
			}
		}
		signed, err := jwt.Sign(tok, jwt.WithKey(jwa.ES256(), key))
		if err != nil {
			t.Fatal(err)
		}
		return string(signed)
	}
	call := func(method, tok, body string) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, base+"/docs", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, strings.TrimSpace(string(b))
	}
	ta, tb, none := token(&a), token(&b), token(nil)
	for _, c := range []struct{ tok, title string }{{ta, "plan"}, {ta, "roadmap"}, {tb, "budget"}} {
		if code, body := call(http.MethodPost, c.tok, ` + "`" + `{"title":"` + "`" + `+c.title+` + "`" + `"}` + "`" + `); code != http.StatusCreated {
			t.Errorf("POST /docs %s = %d %s", c.title, code, body)
		}
	}
	for _, c := range []struct {
		who, tok string
		code     int
		want     string
	}{
		{"A", ta, http.StatusOK, ` + "`" + `["plan","roadmap"]` + "`" + `},
		{"B", tb, http.StatusOK, ` + "`" + `["budget"]` + "`" + `},
		{"no workspace", none, http.StatusForbidden, "a token for a workspace is required"},
	} {
		code, body := call(http.MethodGet, c.tok, "")
		if code != c.code || !strings.Contains(body, c.want) {
			t.Errorf("GET /docs as %s = %d %s, want %d %s", c.who, code, body, c.code, c.want)
		}
	}
	if code, body := call(http.MethodPost, none, ` + "`" + `{"title":"x"}` + "`" + `); code != http.StatusForbidden || !strings.Contains(body, ` + "`" + `"code":"wrong_tenant"` + "`" + `) {
		t.Errorf("POST /docs with no workspace = %d %s", code, body)
	}
	// A refusal the contract declares, and a body that is not the route's:
	// problems with their codes, and the request's ID.
	for _, c := range []struct {
		body string
		code int
		want string
	}{
		{` + "`" + `{"title":" "}` + "`" + `, http.StatusUnprocessableEntity, ` + "`" + `"code":"title_required"` + "`" + `},
		{` + "`" + `{"title":"x","owner":"me"}` + "`" + `, http.StatusUnprocessableEntity, ` + "`" + `"errors":[{"pointer":"/owner","code":"unknown_field","detail":"is not a field of this body"}]` + "`" + `},
		{` + "`" + `{}` + "`" + `, http.StatusUnprocessableEntity, ` + "`" + `"errors":[{"pointer":"/title","code":"required","detail":"is required"}]` + "`" + `},
		{` + "`" + `{"title":` + "`" + `, http.StatusBadRequest, ` + "`" + `"code":"malformed_body"` + "`" + `},
	} {
		code, body := call(http.MethodPost, ta, c.body)
		if code != c.code || !strings.Contains(body, c.want) || !strings.Contains(body, ` + "`" + `"request_id":"` + "`" + `) {
			t.Errorf("POST /docs %s = %d %s, want %d %s", c.body, code, body, c.code, c.want)
		}
	}
	// Who may call the route comes before what its body is.
	if code, body := call(http.MethodPost, "", ` + "`" + `{}` + "`" + `); code != http.StatusUnauthorized {
		t.Errorf("POST /docs with no token and a body the spec refuses = %d %s, want 401", code, body)
	}
	// Each document's object, in its workspace's place in the store.
	wantKeys := []string{"docs/" + a.String() + "/titles/plan.txt", "docs/" + a.String() + "/titles/roadmap.txt", "docs/" + b.String() + "/titles/budget.txt"}
	slices.Sort(wantKeys)
	if keys := storagetest.Keys(t, objectsURL); !slices.Equal(keys, wantKeys) {
		t.Errorf("the objects' keys\n%q\nwant\n%q", keys, wantKeys)
	}

	// B frozen (scaffold tenant-gate): its writes are refused before the
	// route runs, its reads pass, and A still writes.
	if _, err := db.Exec(t.Context(), "UPDATE docs.workspaces SET frozen = true WHERE id = $1", b); err != nil {
		t.Fatal(err)
	}
	if code, body := call(http.MethodPost, tb, ` + "`" + `{"title":"forecast"}` + "`" + `); code != http.StatusForbidden || !strings.Contains(body, ` + "`" + `"code":"tenant_read_only"` + "`" + `) {
		t.Errorf("POST /docs in a frozen workspace = %d %s, want 403 tenant_read_only", code, body)
	}
	if code, body := call(http.MethodGet, tb, ""); code != http.StatusOK || !strings.Contains(body, ` + "`" + `["budget"]` + "`" + `) {
		t.Errorf("GET /docs in a frozen workspace = %d %s, want its documents", code, body)
	}
	if code, body := call(http.MethodPost, ta, ` + "`" + `{"title":"forecast"}` + "`" + `); code != http.StatusCreated {
		t.Errorf("POST /docs in a writable workspace = %d %s", code, body)
	}

	// Started, the service keeps A and B in reports' list; Tally, every second,
	// then runs once in each, in each period.
	waitFor(t, 60*time.Second, "Tally to run in both workspaces", func() bool {
		got := query("SELECT DISTINCT workspace_id::text FROM reports.tallies ORDER BY 1")
		return len(got) == 2
	})
	if got, want := query("SELECT workspace_id::text FROM reports.tallies GROUP BY 1 ORDER BY 1"), sorted(a.String(), b.String()); !slices.Equal(got, want) {
		t.Errorf("Tally ran in workspaces %q, want %q", got, want)
	}
	if dup := query(` + "`" + `SELECT format('%s %s', args->>'tenant', args->>'period') FROM reports.river_job
		WHERE kind = 'reports.Tally' GROUP BY args->>'tenant', args->>'period' HAVING count(*) > 1` + "`" + `); len(dup) > 0 {
		t.Errorf("Tally queued more than once for a workspace and period: %q", dup)
	}
	// Stopped, the service has finished and recorded every run it began.
	stop()
	if bad := query(` + "`" + `SELECT j.tenant FROM (SELECT args->>'tenant' AS tenant, count(*) AS runs FROM reports.river_job
		WHERE kind = 'reports.Tally' AND state = 'completed' GROUP BY 1) j
		WHERE j.runs <> (SELECT count(*) FROM reports.tallies t WHERE t.workspace_id::text = j.tenant)` + "`" + `); len(bad) > 0 {
		t.Errorf("Tally's runs and the rows they wrote in their workspace differ for %q", bad)
	}
}

func sorted(s ...string) []string {
	slices.Sort(s)
	return s
}

// freeAddr returns a loopback address no one listens on.
func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

// runFor runs cmd until it exits, or d passes, and returns its output.
func runFor(cmd *exec.Cmd, d time.Duration) ([]byte, error) {
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return out.Bytes(), err
	case <-time.After(d):
		_ = cmd.Process.Kill()
		<-done
		return out.Bytes(), fmt.Errorf("still running after %s", d)
	}
}

func waitFor(t *testing.T, d time.Duration, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

`

// e2eDocs writes the docs module: documents of a workspace, over HTTP,
// and the registry of workspaces.
func e2eDocs(write func(string, string), patch func(string, string, string)) {
	m := "internal/modules/docs/"
	patch(m+"docs.go", "type Service interface {\n", `type Service interface {
	// Add adds a document to the caller's workspace.
	Add(ctx context.Context, title string) error
	// List lists the documents of the caller's workspace.
	List(ctx context.Context) ([]string, error)
`)
	write(m+"errors.go", `package docs

import (
	"errors"

	"github.com/acme/shop/internal/kernel/problem"
)

// ErrNoWorkspace is returned when a request is for no workspace.
var ErrNoWorkspace = errors.New("docs: no workspace")

// ErrNoTitle is returned for a document without a title.
var ErrNoTitle = problem.Invalid("title_required", "a document needs a title")

// CodeTitleTaken: the workspace has a document of that title already.
const CodeTitleTaken problem.Code = "title_taken"
`)
	write(m+"internal/adapter/store/schema/00002_docs.sql", `-- +goose Up
CREATE TABLE docs (
    workspace_id uuid NOT NULL,
    id uuid NOT NULL,
    title text NOT NULL,
    PRIMARY KEY (workspace_id, id)
);
CREATE TABLE workspaces (id uuid PRIMARY KEY, frozen boolean NOT NULL DEFAULT false);

-- +goose Down
DROP TABLE workspaces;
DROP TABLE docs;
`)
	write(m+"internal/adapter/store/queries/docs.sql", `-- name: AddDoc :exec
INSERT INTO docs (workspace_id, id, title) VALUES ($1, $2, $3);

-- name: ListDocs :many
SELECT title FROM docs ORDER BY title;

-- name: ListWorkspaces :many
SELECT id FROM workspaces WHERE id > $1 ORDER BY id LIMIT $2;

-- name: WorkspaceFrozen :one
SELECT frozen FROM workspaces WHERE id = $1;
`)
	patch(m+"internal/adapter/store/global.go", "return map[string]string{}", `return map[string]string{"workspaces": "the registry of workspaces"}`)
	write(m+"internal/adapter/store/store.go", `// Package store is the docs module's app.Store on PostgreSQL.
package store

import (
	"context"
	"errors"
	"uuid"

	"github.com/jackc/pgx/v5"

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
	return queries(ctx, s.db).AddDoc(ctx, sqlcdb.AddDocParams{WorkspaceID: ws, ID: uuid.NewV7(), Title: title})
}

// List returns the titles of the documents ctx's workspace sees.
func (s *Store) List(ctx context.Context) ([]string, error) {
	return queries(ctx, s.db).ListDocs(ctx)
}

// Workspaces lists up to limit workspace IDs after after, in ID order.
func (s *Store) Workspaces(ctx context.Context, after uuid.UUID, limit int) ([]uuid.UUID, error) {
	return queries(ctx, s.db).ListWorkspaces(ctx, sqlcdb.ListWorkspacesParams{ID: after, Limit: int32(limit)})
}

// Frozen reports whether workspace id is frozen; one it does not list is not.
func (s *Store) Frozen(ctx context.Context, id uuid.UUID) (bool, error) {
	frozen, err := queries(ctx, s.db).WorkspaceFrozen(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return frozen, err
}
`)
	write(m+"internal/app/readonly.go", `package app

import (
	"context"
	"uuid"

	"github.com/acme/shop/internal/kernel/problem"
)

// ReadOnly refuses a change to a frozen workspace.
func (s *Service) ReadOnly(ctx context.Context, id uuid.UUID) error {
	frozen, err := s.ports.Store.Frozen(ctx, id)
	if err == nil && frozen {
		return problem.ErrTenantReadOnly
	}
	return err
}
`)
	write(m+"internal/app/readonly_test.go", `package app

import "testing"

func TestReadOnly(t *testing.T) {
	t.Skip("the end-to-end test freezes a workspace")
}
`)
	patch(m+"internal/app/ports.go", "package app\n", "package app\n\nimport (\n\t\"context\"\n\t\"uuid\"\n)\n")
	patch(m+"internal/app/ports.go", "\t// Add the methods the Service needs (Save, Get, ...).\n", `	Add(ctx context.Context, ws uuid.UUID, title string) error
	List(ctx context.Context) ([]string, error)
	Workspaces(ctx context.Context, after uuid.UUID, limit int) ([]uuid.UUID, error)
	Frozen(ctx context.Context, id uuid.UUID) (bool, error)
`)
	patch(m+"internal/app/ports.go", "\t// Add the methods the Service needs.\n", "\tSaveTitle(ctx context.Context, title string) error\n")
	write(m+"internal/adapter/objects/title.go", `package objects

import (
	"context"
	"strings"
)

// SaveTitle stores a document's title as an object of the context's
// workspace.
func (o *Objects) SaveTitle(ctx context.Context, title string) error {
	return o.bucket.Put(ctx, "titles/"+title+".txt", strings.NewReader(title), int64(len(title)), "text/plain")
}
`)
	patch(m+"internal/adapter/objects/global.go", "return map[string]string{}", `return map[string]string{"templates/": "the documents' templates, which every workspace shares"}`)
	write(m+"internal/app/docs.go", `package app

import (
	"context"
	"strings"

	"github.com/acme/shop/internal/kernel/workspace"
	"github.com/acme/shop/internal/modules/docs"
)

// Add adds a document to ctx's workspace.
func (s *Service) Add(ctx context.Context, title string) error {
	ws, ok := workspace.From(ctx)
	if !ok {
		return docs.ErrNoWorkspace
	}
	if strings.TrimSpace(title) == "" {
		return docs.ErrNoTitle
	}
	if err := s.ports.Store.Add(ctx, ws, title); err != nil {
		return err
	}
	return s.ports.Objects.SaveTitle(ctx, title)
}

// List lists the documents of ctx's workspace.
func (s *Service) List(ctx context.Context) ([]string, error) {
	return s.ports.Store.List(ctx)
}
`)
	patch(m+"internal/app/tenants.go", "\treturn nil, nil\n", "\treturn s.ports.Store.Workspaces(ctx, after, limit)\n")
	write(m+"internal/adapter/httpapi/httpapi.go", `// Package httpapi serves the docs module over HTTP.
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
	mux.Handle("GET /docs", auth.Required(http.HandlerFunc(h.list), docs.ScopeRead))
	mux.Handle("POST /docs", auth.Required(http.HandlerFunc(h.add), docs.ScopeWrite))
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

type addRequest struct {
	Title string `+"`json:\"title\"`"+`
}

func (h *Handler) add(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := auth.RequireTenant(w, r, docs.ScopeWrite); !ok {
		return
	}
	var req addRequest
	if err := httpjson.Decode(w, r, &req); err != nil {
		httpjson.Fail(w, r, h.logger, err)
		return
	}
	if err := h.svc.Add(r.Context(), req.Title); err != nil {
		httpjson.Fail(w, r, h.logger, err)
		return
	}
	w.WriteHeader(http.StatusCreated)
}
`)
}

// e2eReports writes the reports module: Tally, a per-tenant job, records
// each run in its workspace.
func e2eReports(write func(string, string), patch func(string, string, string)) {
	m := "internal/modules/reports/"
	write(m+"internal/adapter/store/schema/00002_tallies.sql", `-- +goose Up
CREATE TABLE tallies (
    workspace_id uuid NOT NULL,
    id uuid NOT NULL,
    PRIMARY KEY (workspace_id, id)
);

-- +goose Down
DROP TABLE tallies;
`)
	write(m+"internal/adapter/store/queries/tallies.sql", `-- name: AddTally :exec
INSERT INTO tallies (workspace_id, id) VALUES ($1, $2);
`)
	write(m+"internal/adapter/store/store.go", `// Package store is the reports module's app.Store on PostgreSQL.
package store

import (
	"context"
	"uuid"

	"github.com/acme/shop/internal/modules/reports/internal/adapter/store/sqlcdb"
	"github.com/acme/shop/internal/modules/reports/internal/app"
	"github.com/acme/shop/internal/platform/postgres"
)

// Store is the reports module's app.Store on PostgreSQL.
type Store struct {
	db *postgres.DB
}

var _ app.Store = (*Store)(nil)

// New returns the Store on db, the module's handle on the pool.
func New(db *postgres.DB) *Store {
	return &Store{db: db}
}

// AddTally records a run of Tally in workspace ws.
func (s *Store) AddTally(ctx context.Context, ws uuid.UUID) error {
	return queries(ctx, s.db).AddTally(ctx, sqlcdb.AddTallyParams{WorkspaceID: ws, ID: uuid.NewV7()})
}
`)
	patch(m+"internal/app/ports.go", "package app\n", "package app\n\nimport (\n\t\"context\"\n\t\"uuid\"\n)\n")
	patch(m+"internal/app/ports.go", "\t// Add the methods the Service needs (Save, Get, ...).\n", "\tAddTally(ctx context.Context, ws uuid.UUID) error\n")
	patch(m+"internal/app/jobs.go", "import (\n\t\"context\"\n\t\"time\"\n)", "import (\n\t\"context\"\n\t\"errors\"\n\t\"time\"\n\n\t\"github.com/acme/shop/internal/kernel/workspace\"\n)")
	patch(m+"internal/app/jobs.go", "func (s *Service) RunTally(ctx context.Context, j Tally) error {\n\treturn nil\n}", `func (s *Service) RunTally(ctx context.Context, j Tally) error {
	ws, ok := workspace.From(ctx)
	if !ok {
		return errors.New("tally: no workspace")
	}
	return s.ports.Store.AddTally(ctx, ws)
}`)
}
