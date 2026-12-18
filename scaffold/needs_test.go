package main

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// TestNeeds: what a process builds, from what it runs.
func TestNeeds(t *testing.T) {
	// web calls pricing, which calls rates; orders' events are relayed from
	// its outbox, and billing handles them; shop's are delivered as they are
	// published, and notes handles them, calling mailer.
	n := needs{
		deps:        depGraph{"web": {"pricing"}, "pricing": {"rates"}, "notes": {"mailer"}},
		subscribers: map[string][]string{"orders": {"billing"}, "shop": {"notes"}, "billing": {"ledger"}},
		relayed:     map[string]bool{"orders": true, "billing": true},
	}
	for _, c := range []struct {
		base   []string
		relays bool
		want   string
	}{
		{nil, true, ""},
		{[]string{"web"}, false, "pricing rates web"},
		{[]string{"orders"}, false, "orders"},
		{[]string{"orders"}, true, "billing ledger orders"},
		{[]string{"shop"}, false, "mailer notes shop"},
		{[]string{"rates", "web"}, true, "pricing rates web"},
	} {
		if got := strings.Join(n.of(c.base, c.relays), " "); got != c.want {
			t.Errorf("needs of %v, relays %v: %s; want %s", c.base, c.relays, got, c.want)
		}
	}
}

// TestGateRegistryServes: a process serving routes builds the registry,
// which the tenant gate asks before each write, though it has no routes.
func TestGateRegistryServes(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(p.enable("postgres"))
	must(p.enable("auth"))
	must(p.enable("openapi"))
	must(p.enableTenancy("workspace"))
	must(p.newModule("accounts"))
	must(p.newModule("shop"))
	must(p.addAdapter("shop", "httpapi"))
	must(p.setTenantRegistry("accounts"))
	must(p.enableTenantGate())
	src, err := os.ReadFile(p.file("internal", "root", "modules_gen.go"))
	must(err)
	if flat := strings.Join(strings.Fields(string(src)), " "); !strings.Contains(flat, `case routes: names = []string{"accounts", "shop"}`) {
		t.Errorf("a process serving routes does not build the registry:\n%s", src)
	}
}

// TestProcessBuildsWhatItNeeds: a service whose processes serve different
// modules: each starts without the other's settings, and is ready while the
// other's outside service is down. An event published in an api process
// reaches its subscriber, which has no routes of its own.
func TestProcessBuildsWhatItNeeds(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	edit := func(name string, pairs ...string) {
		t.Helper()
		b, err := os.ReadFile(name)
		must(err)
		s := string(b)
		for i := 0; i < len(pairs); i += 2 {
			if !strings.Contains(s, pairs[i]) {
				t.Fatalf("%s lacks %q:\n%s", name, pairs[i], s)
			}
			s = strings.Replace(s, pairs[i], pairs[i+1], 1)
		}
		must(os.WriteFile(name, []byte(s), 0o644))
	}
	// shop: routes, calling pricing; its event is handled by notes. robot: a
	// worker with a gateway of its own. tool: a command.
	for _, m := range []string{"shop", "pricing", "notes", "robot", "tool"} {
		must(p.newModule(m))
	}
	must(p.addAdapter("shop", "httpapi"))
	must(p.addDep("shop", "pricing"))
	must(p.addEvent("shop", "Sold"))
	must(p.addSubscription("notes", "shop", "Sold"))
	must(p.addAdapter("robot", "worker"))
	must(p.addGateway("robot", "arm"))
	must(p.addAdapter("tool", "cli"))
	must(p.addGateway("shop", "bank"))
	for _, s := range []string{"shop", "pricing", "notes", "robot", "tool"} {
		must(p.addSetting(s, "Place", "string", "", false))
	}
	// Each gateway's service is down.
	for m, g := range map[string]string{"robot": "arm", "shop": "bank"} {
		dir := p.moduleFile(m, "internal", "adapter", "gateway", g)
		must(os.WriteFile(dir+"/ready.go", []byte("package "+g+"\n\nimport (\n\t\"context\"\n\t\"errors\"\n)\n\n// Ready reports whether the service answers.\nfunc (g *Gateway) Ready(context.Context) error { return errors.New(\"down\") }\n"), 0o644))
	}
	edit(p.moduleFile("tool", "internal", "adapter", "cli", "cli.go"),
		"		// \"import\": c.importFile, // <service> tool import -file orders.csv\n",
		"		\"hello\": func(_ context.Context, _ []string, _ io.Reader, out io.Writer) error { _, err := io.WriteString(out, \"hello\"); return err },\n")
	must(p.sync())
	goCmd(t, p.root, "fmt", "./...")
	for _, m := range []string{"shop", "pricing", "notes", "robot", "tool"} {
		env := p.moduleFile(m, m+"test", "env.go")
		b, err := os.ReadFile(env)
		must(err)
		if !strings.Contains(string(b), strings.ToUpper(m)+`_PLACE": "x"`) {
			b = []byte(strings.Replace(string(b), "return map[string]string{", "return map[string]string{\n\t\t\""+strings.ToUpper(m)+"_PLACE\": \"x\",\n\t", 1))
			b = []byte(strings.Replace(string(b), "\n\t\""+"\n\t", "\n\t", 1))
			// The line written for the setting, when there is one, goes.
			lines := slices.DeleteFunc(strings.Split(string(b), "\n"), func(l string) bool { return strings.Contains(l, `_PLACE": ""`) })
			must(os.WriteFile(env, []byte(strings.Join(lines, "\n")), 0o644))
		}
	}
	goCmd(t, p.root, "fmt", "./...")
	const test = `package root

import (
	"bytes"
	"context"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"MODULE/internal/modules/shop"
	"MODULE/internal/platform/eventbus"
)

func TestNeeded(t *testing.T) {
	for _, c := range []struct {
		worker, routes bool
		command, want  string
	}{
		{true, true, "", "notes pricing robot shop tool"},
		{false, false, "", "notes pricing robot shop tool"},
		{false, true, "", "notes pricing shop"},
		{true, false, "", "robot"},
		{false, false, "tool", "tool"},
		{false, false, "nobody", ""},
	} {
		if got := strings.Join(slices.Sorted(maps.Keys(neededModules(c.worker, c.routes, c.command))), " "); got != c.want {
			t.Errorf("worker %v, routes %v, command %q: %s; want %s", c.worker, c.routes, c.command, got, c.want)
		}
	}
}

func TestProcesses(t *testing.T) {
	// What each process needs, and no more, is enough for it to load.
	for process, c := range map[string]struct{ vars, notReady string }{
		"api":    {"SHOP PRICING NOTES", "shop/bank"},
		"worker": {"ROBOT", "robot/arm"},
		"all":    {"SHOP PRICING NOTES ROBOT TOOL", "robot/arm, shop/bank"},
	} {
		vars := map[string]string{"PROCESS": process}
		for _, m := range strings.Fields(c.vars) {
			vars[m+"_PLACE"] = "x"
		}
		cfg, err := LoadConfig(func(k string) string { return vars[k] })
		if err != nil {
			t.Errorf("PROCESS=%s with its own settings: %v", process, err)
			continue
		}
		svc, err := build(t.Context(), cfg, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		defer svc.close()
		w := httptest.NewRecorder()
		svc.health.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		if !strings.Contains(w.Body.String(), "\"not ready: "+c.notReady+"\"") {
			t.Errorf("PROCESS=%s is not ready for %s; want %s alone", process, w.Body, c.notReady)
		}
		delete(vars, strings.Fields(c.vars)[0]+"_PLACE")
		if _, err := LoadConfig(func(k string) string { return vars[k] }); err == nil || !strings.Contains(err.Error(), "_PLACE is not set") {
			t.Errorf("PROCESS=%s without a setting it needs: %v", process, err)
		}
	}
	// A command needs its module alone.
	vars := map[string]string{"TOOL_PLACE": "x"}
	var out, logged bytes.Buffer
	if code := mainWith(func(k string) string { return vars[k] }, []string{"tool", "hello"}, &out, &logged); code != 0 || out.String() != "hello" {
		t.Errorf("a command with its module's settings alone: exit code %d, %q\n%s", code, out.String(), logged.String())
	}
}

// TestEventInAPI: the module that handles what the routes publish is there.
func TestEventInAPI(t *testing.T) {
	cfg := ConfigForTest(t, Set("PROCESS", "api"))
	var failed []string
	bus := eventbus.New(func(_ context.Context, event string, err error) { failed = append(failed, event+": "+err.Error()) })
	mods, err := buildModules(t.Context(), cfg, slog.New(slog.DiscardHandler), bus, http.NewServeMux())
	if err != nil {
		t.Fatal(err)
	}
	defer mods.close()
	if err := eventbus.Publish(t.Context(), bus, shop.Sold{}); err != nil {
		t.Fatal(err)
	}
	if len(failed) != 1 || !strings.Contains(failed[0], "handled by notes") {
		t.Errorf("the event reached %v, want notes' handler", failed)
	}
}
`
	handler := p.moduleFile("notes", "internal", "app")
	entries, err := os.ReadDir(handler)
	must(err)
	found := false
	for _, e := range entries {
		b, err := os.ReadFile(handler + "/" + e.Name())
		must(err)
		i := strings.Index(string(b), "func (s *Service) HandleShopSold(")
		if i < 0 {
			continue
		}
		found = true
		j := i + strings.Index(string(b)[i:], "{\n")
		src := string(b)[:j] + "{\n\treturn errors.New(\"handled by notes\")\n}\n"
		src = strings.Replace(src, "import (\n", "import (\n\t\"errors\"\n", 1)
		if !strings.Contains(src, "\"errors\"") {
			src = strings.Replace(src, "import \"context\"", "import (\n\t\"context\"\n\t\"errors\"\n)", 1)
		}
		must(os.WriteFile(handler+"/"+e.Name(), []byte(src), 0o644))
	}
	if !found {
		t.Fatal("notes has no handler for shop's event")
	}
	must(os.WriteFile(p.file("internal", "root", "needs_test.go"), []byte(strings.ReplaceAll(test, "MODULE", p.modPath)), 0o644))
	goCmd(t, p.root, "fmt", "./...")
	goCmd(t, p.root, "vet", "./...")
	goCmd(t, p.root, "test", "-count=1", "./internal/root")
	must(os.Remove(p.file("internal", "root", "needs_test.go")))
	checkRules(t, p.root)
}
