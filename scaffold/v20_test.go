package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestSharedLimitJobs: jobs of two modules that name one limit share it, a
// limit and timeout from each module's settings or constants; a name with no
// number beside it, or one that is no name, is refused.
func TestSharedLimitJobs(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(p.enable("postgres"))
	for m, job := range map[string]string{"notes": "Write", "reports": "Translate"} {
		must(p.newModule(m))
		must(p.addJob(m, job, "", false))
	}
	must(p.addSetting("notes", "MaxModelCalls", "int", "3", true))
	must(p.addSetting("notes", "ModelTimeout", "time.Duration", "30m", true))
	options := func(m, src string) error {
		must(os.WriteFile(p.moduleFile(m, "internal", "app", "options.go"), []byte("package app\n\n"+src), 0o644))
		return p.sync()
	}
	must(options("notes", `import "time"

// WriteSharedLimit is the model's budget, which every job that calls it shares.
const WriteSharedLimit = "model"

// WriteMaxRunning is how many calls the model takes at once.
func (s Settings) WriteMaxRunning() int { return s.MaxModelCalls }

// WriteTimeout outlasts a call.
func (s Settings) WriteTimeout() time.Duration { return s.ModelTimeout + time.Minute }
`))
	must(options("reports", `// TranslateSharedLimit is the model's budget, which every job that calls it shares.
const TranslateSharedLimit = "model"

// TranslateMaxRunning is how many calls the model takes at once.
const TranslateMaxRunning = 3
`))
	read := func(name string) string {
		b, err := os.ReadFile(name)
		must(err)
		return strings.Join(strings.Fields(string(b)), " ")
	}
	notes, reports, root := read(p.moduleFile("notes", "internal", "adapter", "jobs", "jobs_gen.go")),
		read(p.moduleFile("reports", "internal", "adapter", "jobs", "jobs_gen.go")), read(p.file("internal", "root", "modules_gen.go"))
	for want, in := range map[string]string{
		`shared: shared.Of("model", settings.WriteMaxRunning(), "notes.Write")`:    notes,
		`return w.shared.Run(ctx, w.queue, w.timeout, func(ctx context.Context)`:   notes,
		`return w.shared.Timeout(w.timeout)`:                                       notes,
		`shared: shared.Of("model", app.TranslateMaxRunning, "reports.Translate")`: reports,
		`return w.shared.Run(ctx, w.queue, 0, func(ctx context.Context)`:           reports,
		`sharedLimits := jobqueue.NewSharedLimits()`:                               root,
		`if err := sharedLimits.Err(); err != nil {`:                               root,
	} {
		if !strings.Contains(in, want) {
			t.Errorf("the generated code lacks %q:\n%s", want, in)
		}
	}
	goCmd(t, p.root, "vet", "./...")
	goCmd(t, p.root, "test", "-count=1", "./internal/root")
	checkRules(t, p.root)

	for src, want := range map[string]string{
		"const TranslateSharedLimit = \"model\"\n":                                      "add TranslateMaxRunning",
		"const TranslateSharedLimit = \"The Model\"\n\nconst TranslateMaxRunning = 3\n": "write the limit's name",
		"const TranslateSharedLimit = 3\n\nconst TranslateMaxRunning = 3\n":             "write the limit's name",
	} {
		if err := options("reports", src); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("sync with %q: %v, want an error with %q", src, err, want)
		}
	}
	if err := p.addJob("reports", "MailSharedLimit", "", false); err == nil {
		t.Error("scaffold accepted a job named …SharedLimit")
	}

	// Two numbers for one limit stop the service at start.
	must(options("reports", "const TranslateSharedLimit = \"model\"\n\nconst TranslateMaxRunning = 5\n"))
	out, err := goOutput(p.root, "test", "-count=1", "./internal/root")
	if err == nil || !strings.Contains(out, `share the limit \"model\"`) && !strings.Contains(out, `share the limit "model"`) {
		t.Errorf("a service whose jobs do not agree on their limit: %v\n%s", err, out)
	}
}

// TestRouteWrappers: the architecture test takes a route inside
// WithHeaders, and an Optional one, and still refuses one that says nothing.
func TestRouteWrappers(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(p.enable("auth"))
	must(p.newModule("orders"))
	must(p.addAdapter("orders", "httpapi"))
	api := p.moduleFile("orders", "internal", "adapter", "httpapi", "httpapi.go")
	b, err := os.ReadFile(api)
	must(err)
	const example = "	// mux.Handle(\"GET /orders/{id}\", auth.Required(http.HandlerFunc(h.get), orders.ScopeRead))\n"
	if !strings.Contains(string(b), example) {
		t.Fatalf("httpapi.go has no example route:\n%s", b)
	}
	write := func(routes string) {
		src := strings.Replace(string(b), example, routes, 1)
		src = strings.Replace(src, "	\""+p.modPath+"/internal/modules/orders\"\n", "	\""+p.modPath+"/internal/modules/orders\"\n	\""+p.modPath+"/internal/platform/auth\"\n", 1)
		must(os.WriteFile(api, []byte(src+`
func (h *Handler) get(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }

func cors(h http.Header, _ *http.Request) { h.Set("Access-Control-Allow-Origin", "*") }
`), 0o644))
		must(p.sync())
	}
	write(`	mux.Handle("GET /orders/{id}", auth.WithHeaders(cors, auth.Resource(nil, auth.Required(http.HandlerFunc(h.get)))))
	mux.Handle("OPTIONS /orders/{id}", auth.WithHeaders(cors, auth.Anonymous(http.HandlerFunc(h.get))))
	mux.Handle("GET /orders/callback", auth.Optional(http.HandlerFunc(h.get)))
`)
	goCmd(t, p.root, "vet", "./...")
	checkRules(t, p.root)
	write("	mux.Handle(\"GET /orders/{id}\", auth.WithHeaders(cors, http.HandlerFunc(h.get)))\n	mux.Handle(\"GET /orders/callback\", auth.Optional(http.HandlerFunc(h.get)))\n")
	if out, err := goOutput(p.root, "test", "-count=1", "./internal/archtest"); err == nil || strings.Count(out, "a route registered without saying who may call it") != 1 {
		t.Errorf("a route inside WithHeaders that says nothing: %v\n%s", err, out)
	}
}

// goOutput runs go in dir, and returns what it printed.
func goOutput(dir string, args ...string) (string, error) {
	cmd := exec.Command("go", args...)
	cmd.Dir, cmd.Env = dir, append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod")
	out, err := cmd.CombinedOutput()
	return string(out), err
}
