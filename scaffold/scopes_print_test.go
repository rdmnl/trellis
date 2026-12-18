package main

import (
	"encoding/json"
	"strings"
	"testing"
)

var printedScopes = []scopeInfo{
	{Module: "audit", Const: "ScopeRead", Value: "audit:read", File: "internal/modules/audit/scopes.go",
		Doc: "ScopeRead lets a caller read and export the workspace's audit log, every entry of it, and filter it by member, by date and by kind. Without it those routes answer 403 missing_scope."},
	{Module: "billing", Const: "ScopeManage", Value: "billing:manage", File: "internal/modules/billing/scopes.go"},
}

func TestWriteScopes(t *testing.T) {
	var b strings.Builder
	writeScopes(&b, printedScopes, false)
	want := `audit:read      Lets a caller read and export the workspace's audit log, every
                entry of it, and filter it by member, by date and by kind.
billing:manage  (no doc)
`
	if got := b.String(); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestWriteScopesFull(t *testing.T) {
	var b strings.Builder
	writeScopesFull(&b, printedScopes, false)
	want := `audit:read  audit.ScopeRead
    Lets a caller read and export the workspace's audit log, every entry of it,
    and filter it by member, by date and by kind. Without it those routes answer
    403 missing_scope.

billing:manage  billing.ScopeManage
    (no doc)
`
	if got := b.String(); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestWriteScopesJSON(t *testing.T) {
	var b strings.Builder
	if err := writeScopesJSON(&b, printedScopes); err != nil {
		t.Fatal(err)
	}
	var got []map[string]string
	if err := json.Unmarshal([]byte(b.String()), &got); err != nil {
		t.Fatalf("%v\n%s", err, b.String())
	}
	want := map[string]string{
		"scope":    "audit:read",
		"module":   "audit",
		"constant": "audit.ScopeRead",
		"kernel":   "scopes.AuditRead",
		"file":     "internal/modules/audit/scopes.go",
		"summary":  "Lets a caller read and export the workspace's audit log, every entry of it, and filter it by member, by date and by kind.",
		"doc":      "Lets a caller read and export the workspace's audit log, every entry of it, and filter it by member, by date and by kind. Without it those routes answer 403 missing_scope.",
	}
	if len(got) != 2 {
		t.Fatalf("got %d scopes, want 2", len(got))
	}
	for k, v := range want {
		if got[0][k] != v {
			t.Errorf("%s: got %q, want %q", k, got[0][k], v)
		}
	}
	if got[1]["summary"] != "" || got[1]["doc"] != "" {
		t.Errorf("a scope without a doc: got %q, %q", got[1]["summary"], got[1]["doc"])
	}

	b.Reset()
	if err := writeScopesJSON(&b, nil); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(b.String()) != "[]" {
		t.Errorf("no scopes: got %q, want []", b.String())
	}
}

func TestWrapLongWord(t *testing.T) {
	got := wrap("a "+strings.Repeat("x", 12)+" b", 10)
	if strings.Join(got, "|") != "a|"+strings.Repeat("x", 12)+"|b" {
		t.Errorf("got %q", got)
	}
}
