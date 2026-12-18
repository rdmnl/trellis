package env_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/env"
)

func TestReader(t *testing.T) {
	vars := map[string]string{
		"A_HOST":    "smtp.example.com",
		"A_PORT":    "25x",
		"A_TIMEOUT": "90s",
		"A_LIST":    " a, ,b ,",
		"A_SECRET":  "hunter2",
	}
	r := env.NewReader(func(k string) string { return vars[k] })
	host := env.Required(r, "A_HOST", env.String)
	port := env.Required(r, "A_PORT", env.Int)
	secret := env.Required(r, "A_SECRET", env.Int)
	timeout := env.Default(r, "A_TIMEOUT", "30s", env.Duration)
	retries := env.Default(r, "A_RETRIES", "3", env.Int)
	debug := env.Default(r, "A_DEBUG", "false", env.Bool)
	list := env.Required(r, "A_LIST", env.Strings)
	user := env.Required(r, "A_USER", env.String)
	empty := env.Default(r, "A_EMPTY", "", env.String)
	r.Add(nil)
	r.Add(errors.New("a settings: retries above 10"))

	if host != "smtp.example.com" || timeout != 90*time.Second || retries != 3 || debug || user != "" || empty != "" {
		t.Errorf("read %q %v %d %v %q %q", host, timeout, retries, debug, user, empty)
	}
	if port != 0 || secret != 0 {
		t.Errorf("a variable that does not parse reads as %d, %d, want zero", port, secret)
	}
	if !slices.Equal(list, []string{"a", "b"}) {
		t.Errorf("list = %q", list)
	}
	err := r.Err()
	want := "A_PORT: not an integer; A_SECRET: not an integer; A_USER is not set; a settings: retries above 10"
	if err == nil || err.Error() != want {
		t.Fatalf("Err = %v\nwant  %s", err, want)
	}
	if strings.Contains(err.Error(), "hunter2") {
		t.Error("an error repeats a variable's value")
	}
}

func TestJoin(t *testing.T) {
	if env.Join(nil, nil) != nil {
		t.Error("Join of nils is not nil")
	}
	boom := errors.New("boom")
	err := env.Join(errors.New("a"), nil, boom)
	if err.Error() != "a; boom" || !errors.Is(err, boom) {
		t.Errorf("Join = %v", err)
	}
	// Two settings sharing a variable that is not set: said once.
	r1, r2 := env.NewReader(func(string) string { return "" }), env.NewReader(func(string) string { return "" })
	env.Required(r1, "SMTP_ADDR", env.String)
	env.Required(r1, "ACCOUNTS_FROM", env.String)
	env.Required(r2, "SMTP_ADDR", env.String)
	if got := env.Join(r1.Err(), r2.Err()).Error(); got != "SMTP_ADDR is not set; ACCOUNTS_FROM is not set" {
		t.Errorf("Join of two readers = %q", got)
	}
}

func TestParsers(t *testing.T) {
	for _, s := range []string{"x", "1.5", ""} {
		if _, err := env.Int(s); err == nil {
			t.Errorf("Int(%q) parsed", s)
		}
	}
	if v, err := env.Int64("9007199254740993"); err != nil || v != 9007199254740993 {
		t.Errorf("Int64 = %d, %v", v, err)
	}
	if v, err := env.Float64("0.25"); err != nil || v != 0.25 {
		t.Errorf("Float64 = %v, %v", v, err)
	}
	for _, bad := range []string{"0s", "-1m", "10"} {
		if _, err := env.PositiveDuration(bad); err == nil {
			t.Errorf("PositiveDuration parsed %q", bad)
		}
	}
	if d, err := env.PositiveDuration("5m"); err != nil || d != 5*time.Minute {
		t.Errorf("PositiveDuration(5m) = %v, %v", d, err)
	}
	if _, err := env.Duration("10"); err == nil {
		t.Error("Duration parsed a number without a unit")
	}
	if v, err := env.Bool("TRUE"); err != nil || !v {
		t.Errorf("Bool = %v, %v", v, err)
	}
	if _, err := env.Bool("yes"); err == nil {
		t.Error("Bool parsed yes")
	}
	if v, err := env.Strings(""); err != nil || v != nil {
		t.Errorf("Strings(\"\") = %q, %v; want nil, nil", v, err)
	}
}
