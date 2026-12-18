package root

import (
	"testing"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/env"
)

// The modules' settings are tested with each module (assembly.LoadSettings);
// these tests read the service's own configuration.

func TestReadConfig(t *testing.T) {
	// What a service with postgres, auth, storage and tickets requires.
	vars := map[string]string{"DATABASE_URL": "postgres://localhost/app", "AUTH_JWKS_URL": "https://issuer.test/jwks",
		"AUTH_ISSUER": "https://issuer.test", "AUTH_AUDIENCE": "app", "AUTH_ALGORITHMS": "RS256",
		"STORAGE_URL": "s3://store.test/bucket?region=r", "TICKET_KEYS": "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="}
	getenv := func(k string) string { return vars[k] }
	read := func() Config {
		t.Helper()
		r := env.NewReader(getenv)
		cfg := readConfig(r)
		if err := r.Err(); err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	if got := read().Addr; got != DefaultAddr {
		t.Errorf("default Addr = %q, want %q", got, DefaultAddr)
	}
	vars["HTTP_ADDR"] = "127.0.0.1:9999"
	if got := read().Addr; got != "127.0.0.1:9999" {
		t.Errorf("Addr = %q, want HTTP_ADDR", got)
	}
	if read().Telemetry.Export {
		t.Error("telemetry exports without OTEL_EXPORTER_OTLP_ENDPOINT")
	}
	vars["OTEL_EXPORTER_OTLP_ENDPOINT"] = "http://localhost:4318"
	if !read().Telemetry.Export {
		t.Error("telemetry does not export with OTEL_EXPORTER_OTLP_ENDPOINT")
	}
	vars["OTEL_SDK_DISABLED"] = "true"
	if read().Telemetry.Export {
		t.Error("telemetry exports with OTEL_SDK_DISABLED=true")
	}
}
