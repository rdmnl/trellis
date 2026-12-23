package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestConstantNames: a module's log messages and span names are constants;
// its own safe keys are in internal/root/telemetry.go, which sync writes
// once, and a key that never leaves the region stops the service.
func TestConstantNames(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(p.newModule("orders"))
	keys := p.file("internal", "root", "telemetry.go")
	src, err := os.ReadFile(keys)
	must(err)
	if strings.Contains(string(src), "DO NOT EDIT") {
		t.Errorf("telemetry.go is the service's own:\n%s", src)
	}
	own := strings.Replace(string(src), "[]string{}", `[]string{"order_id"}`, 1)
	must(os.WriteFile(keys, []byte(own), 0o644))
	must(p.sync())
	if src, err = os.ReadFile(keys); err != nil || string(src) != own {
		t.Errorf("sync changed telemetry.go (%v):\n%s", err, src)
	}

	file := p.moduleFile("orders", "internal", "app", "report.go")
	write := func(body string) {
		t.Helper()
		must(os.WriteFile(file, []byte("package app\n\nimport (\n\t\"context\"\n\t\"log/slog\"\n)\n\n// Report logs an order.\nfunc Report(ctx context.Context, logger *slog.Logger, name string, late bool) {\n"+body+"}\n"), 0o644))
	}
	write("\tconst saved = \"order\" + \" saved\"\n\tmsg := \"order saved\"\n\tif late {\n\t\tmsg = \"order saved late\"\n\t}\n" +
		"\tlogger.InfoContext(ctx, msg, \"name\", name)\n\tlogger.Warn(saved)\n\tlogger.Log(ctx, slog.LevelError, \"failed\")\n")
	checkRules(t, p.root)
	write("\tmsg := \"order of \" + name\n\tif late {\n\t\tmsg = \"late\"\n\t}\n" +
		"\tlogger.InfoContext(ctx, msg)\n\tlogger.Error(\"failed for \" + name)\n\tlogger.Log(ctx, slog.LevelError, name)\n\tlogger.LogAttrs(ctx, slog.LevelError, \"failed\")\n")
	out, err := goTest(p.root, "./internal/archtest").CombinedOutput()
	if n := strings.Count(string(out), "a log message is not a constant"); err == nil || n != 3 {
		t.Errorf("%d messages refused, want 3 (%v):\n%s", n, err, out)
	}
	must(os.Remove(file))

	must(os.WriteFile(keys, []byte(strings.Replace(own, `{"order_id"}`, `{"gen_ai.input.messages"}`, 1)), 0o644))
	bin := filepath.Join(t.TempDir(), "shop")
	goCmd(t, p.root, "build", "-o", bin, "./cmd/shop")
	cmd := exec.Command(bin)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "TELEMETRY_IN_REGION=maybe"}
	out, err = cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "gen_ai.input.messages") || !strings.Contains(string(out), "TELEMETRY_IN_REGION") {
		t.Errorf("a key that never leaves the region, and a bad setting: %v\n%s", err, out)
	}
}
