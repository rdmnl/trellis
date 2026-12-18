package main

import (
	"os"
	"strings"
	"testing"
)

// TestLooksSecret: the names of variables that hold a secret.
func TestLooksSecret(t *testing.T) {
	for name, want := range map[string]bool{
		"ENCRYPTION_KEY": true, "TICKET_KEYS": true, "MAIL_PASSWORD": true, "BOT_TOKEN": true, "HMAC_SECRET": true,
		"SECRET_PREVIOUS": true, "SIGNING_KEY_PREVIOUS": true, "SIGNING_KEY_2": true, "AI_CREDENTIALS_JSON": true, "X_DSN": true,
		"SEAL_PUBLIC_KEY": false, "TOKEN_TTL": false, "KEY_PREFIX": false, "MONKEY": false, "APP_URL": false, "MAX_TOKENS_PER_CALL": false,
	} {
		if looksSecret(name) != want {
			t.Errorf("looksSecret(%s) = %v, want %v", name, !want, want)
		}
	}
	// The platform's say so themselves.
	for _, v := range platformVars(true, true, true, true, "tenant", true) {
		if looksSecret(v.Var) && !v.Secret {
			t.Errorf("platform variable %s looks secret and is not said to be", v.Var)
		}
	}
}

// TestSettingTags: a setting says which values it takes, checked by sync
// and at start, and which settings are secret; scaffold env prints both,
// and a process logs what it runs with, without a secret.
func TestSettingTags(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(p.newModule("orders"))
	must(p.addGateway("orders", "mailer"))
	settings := p.moduleFile("orders", "internal", "app", "settings.go")
	write := func(fields string) error {
		must(os.WriteFile(settings, []byte("package app\n\n// Settings are the orders module's settings.\ntype Settings struct {\n"+fields+"}\n"), 0o644))
		return p.sync()
	}
	for fields, want := range map[string]string{
		"	Mode string `oneof:\"fast,slow\" default:\"medium\"`\n": `default "medium" is not one of fast, slow`,
		"	Modes []string `oneof:\"a,b\" default:\"a, c\"`\n":      `default "c" is not one of a, b`,
		"	Mode string `oneof:\"fast, slow\"`\n":                   "list each value once",
		"	Mode string `oneof:\"fast,fast\"`\n":                    "list each value once",
		"	Mode string `oneof:\"\"`\n":                             "list each value once",
		"	Count int `oneof:\"1,2\"`\n":                            "oneof on a int",
		"	Code string `secret:\"yes\"`\n":                         `says secret:"true"`,
		"	Code string `hidden:\"true\"`\n":                        "a setting takes the tags",
	} {
		if err := write(fields); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("sync with %s: %v, want %q", strings.TrimSpace(fields), err, want)
		}
	}
	must(write(`	// Mode is how orders are packed.
	Mode string ` + "`oneof:\"fast,slow\" default:\"slow\"`" + `
	// Channels are where an order is told of.
	Channels []string ` + "`oneof:\"mail,sms\" default:\"\"`" + `
	// SigningKey signs receipts.
	SigningKey string
	// Hook is the address, with its code, orders are sent to.
	Hook string ` + "`secret:\"true\" default:\"\"`" + `
	// LabelKey is the label orders are sorted by.
	LabelKey string ` + "`secret:\"false\" default:\"size\"`" + `
	// Limit is a number.
	Limit int ` + "`default:\"5\"`" + `
`))
	listed, err := p.envFile()
	must(err)
	for _, want := range []string{
		`# orders: Settings.Mode, string, default "slow", one of fast slow.`,
		`# orders: Settings.Channels, []string, default "", one of mail sms.`,
		"# orders: Settings.SigningKey, string, required, secret.",
		`# orders: Settings.Hook, string, default "", secret.`,
		`# orders: Settings.LabelKey, string, default "size".`,
	} {
		if !strings.Contains(listed, want+"\n") {
			t.Errorf("scaffold env lacks %q:\n%s", want, listed)
		}
	}
	must(os.WriteFile(p.file("internal", "root", "settingslog_test.go"), []byte(`package root

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestSettingsLogged(t *testing.T) {
	vars := map[string]string{"HTTP_ADDR": "127.0.0.1:bad", "ORDERS_MODE": "fast", "ORDERS_CHANNELS": "sms",
		"ORDERS_SIGNING_KEY": "hunter2", "ORDERS_HOOK": "https://hooks.example.com/hunter2", "OTEL_EXPORTER_OTLP_ENDPOINT": ""}
	run := func() []string {
		var stderr bytes.Buffer
		if code := mainWith(func(k string) string { return vars[k] }, nil, &stderr, &stderr); code != 1 {
			t.Fatalf("exit code %d, want 1: the address is no address", code)
		}
		if strings.Contains(stderr.String(), "hunter2") {
			t.Errorf("a secret is logged:\n%s", stderr.String())
		}
		return strings.Split(stderr.String(), "\n")
	}
	var rec struct {
		Level, Msg, Process string
		Set, Default        map[string]string
	}
	if err := json.Unmarshal([]byte(run()[0]), &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Msg != "settings" || rec.Level != "INFO" || rec.Process != "all" {
		t.Errorf("the first record is %+v, want the settings", rec)
	}
	for name, want := range map[string]string{"HTTP_ADDR": "127.0.0.1:bad", "ORDERS_MODE": "fast", "ORDERS_CHANNELS": "sms",
		"ORDERS_SIGNING_KEY": "[secret]", "ORDERS_HOOK": "[secret]"} {
		if rec.Set[name] != want {
			t.Errorf("%s is logged as %q among those set, want %q", name, rec.Set[name], want)
		}
	}
	for name, want := range map[string]string{"ORDERS_LIMIT": "5", "ORDERS_LABEL_KEY": "size", "LOG_LEVEL": "info", "OTEL_EXPORTER_OTLP_ENDPOINT": ""} {
		if got, ok := rec.Default[name]; !ok || got != want {
			t.Errorf("%s is logged as %q, %v among the defaults, want %q", name, got, ok, want)
		}
	}

	vars["ORDERS_MODE"], vars["ORDERS_CHANNELS"] = "hunter2", "sms,hunter2"
	out := run()
	if !strings.Contains(out[0], "ORDERS_MODE: not one of fast, slow; ORDERS_CHANNELS: has an item that is not one of mail, sms") || strings.Contains(out[0], `+"`\"msg\":\"settings\"`"+`) {
		t.Errorf("values that are not among a setting's: %s", out[0])
	}
}
`), 0o644))
	env := p.moduleFile("orders", "orderstest", "env.go")
	b, err := os.ReadFile(env)
	must(err)
	must(os.WriteFile(env, []byte(strings.Replace(string(b), "return map[string]string{", "return map[string]string{\n\t\t\"ORDERS_SIGNING_KEY\": \"k\",\n\t", 1)), 0o644))
	goCmd(t, p.root, "vet", "./...")
	goCmd(t, p.root, "test", "-count=1", "./internal/root")
	must(os.Remove(p.file("internal", "root", "settingslog_test.go"))) // of no source file of the root's
	checkRules(t, p.root)
}
