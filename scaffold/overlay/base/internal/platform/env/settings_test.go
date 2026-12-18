package env_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/env"
)

// TestSettings: what was read, by any nested Reader, once each, and no
// secret in it, said to be one or not.
func TestSettings(t *testing.T) {
	vars := map[string]string{"HOST": "smtp.example.com", "KEY": "hunter2", "MODE": "fast"}
	r := env.NewReader(func(k string) string { return vars[k] })
	r.Secret("KEY", "UNSET_KEY")
	env.Required(r, "HOST", env.String)
	n := r.Nested()
	env.Required(n, "KEY", env.String)
	env.Required(n, "MISSING", env.String)
	env.Default(n, "UNSET_KEY", "", env.String)
	env.Default(r.Nested(), "HOST", "", env.String)
	env.Default(n, "TIMEOUT", "30s", env.Duration)
	want := []env.Setting{
		{Name: "HOST", Value: "smtp.example.com"},
		{Name: "KEY", Value: env.SecretValue},
		{Name: "TIMEOUT", Value: "30s", Default: true},
		{Name: "UNSET_KEY", Default: true},
	}
	if got := r.Settings(); !slices.Equal(got, want) {
		t.Errorf("Settings = %+v\nwant       %+v", got, want)
	}
	other := []env.Setting{{Name: "ADDR", Value: ":1"}, {Name: "HOST", Value: "smtp.example.com"}}
	if got := env.Merge(want, other); !slices.Equal(got, append(other[:1:1], want...)) {
		t.Errorf("Merge = %+v", got)
	}
	if r.Err() != nil || n.Err() == nil {
		t.Errorf("Err = %v, the nested Reader's %v; want the nested one's problem its own", r.Err(), n.Err())
	}
}

// TestSettingsHideCredentials: a value that holds a credential is hidden in
// a variable nobody said is secret.
func TestSettingsHideCredentials(t *testing.T) {
	for v, want := range map[string]string{
		":8080":                      ":8080",
		"10.0.0.0/8, 192.168.0.0/16": "10.0.0.0/8, 192.168.0.0/16",
		"noreply@example.com":        "noreply@example.com",
		"https://app.example.com/x":  "https://app.example.com/x",
		"https://a.example.com,https://b.example.com":  "https://a.example.com,https://b.example.com",
		"postgres://shop:hunter2@db:5432/shop?a=b":     "postgres://…@db:5432/shop?…",
		"postgres://shop:hunter2@db1:5432,db2:5432/s":  "postgres://…@db1:5432,db2:5432/s",
		"https://hunter2@errors.example.com/12":        "https://…@errors.example.com/12",
		"https://x.example.com/cb?key=hunter2#hunter2": "https://x.example.com/cb?…#…",
		"postgres://shop:hun/hunter2@db/shop":          env.SecretValue,
		"postgres://shop:12/hunter2@db/shop":           env.SecretValue,
		"postgres://shop:12?hunter2@db/shop":           env.SecretValue,
		"postgres://shop:12#hunter2@db/shop":           env.SecretValue,
		"https://a,https://u:hunter2@b":                env.SecretValue,
		"https://u:p@a/x,https://u:hunter2@b":          env.SecretValue,
		"https://u:p@a,https://u:hunter2@b":            env.SecretValue,
		"host=db user=shop password=hunter2":           env.SecretValue,
		"host=db user=shop Password = hunter2":         env.SecretValue,
		"shop:hunter2@smtp.example.com:587":            env.SecretValue,
		"-----BEGIN PRIVATE KEY-----\nhunter2":         env.SecretValue,
		`{"kty":"EC","d":"hunter2"}`:                   env.SecretValue,
		strings.Repeat("é", 300):                       strings.Repeat("é", 200) + "…",
	} {
		r := env.NewReader(func(string) string { return v })
		env.Required(r, "V", env.String)
		if got := r.Settings()[0].Value; got != want {
			t.Errorf("%q is shown as %q, want %q", v, got, want)
		}
	}
}

func TestOneOf(t *testing.T) {
	one, each := env.OneOf("fast", "slow"), env.EachOneOf("a", "b")
	for _, v := range []string{"", "fast", "slow"} {
		if got, err := one(v); err != nil || got != v {
			t.Errorf("OneOf of %q = %q, %v", v, got, err)
		}
	}
	if _, err := one("hunter2"); err == nil || err.Error() != "not one of fast, slow" {
		t.Errorf("OneOf of another value: %v", err)
	}
	if got, err := each(" b, a"); err != nil || !slices.Equal(got, []string{"b", "a"}) {
		t.Errorf("EachOneOf = %v, %v", got, err)
	}
	if _, err := each("a,hunter2"); err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("EachOneOf with another item: %v", err)
	}
}
