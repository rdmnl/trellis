package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// The tenant gate (scaffold tenant-gate) keeps read-only tenants from being
// changed: the root asks the registry module's ReadOnly before every
// request that may write in a tenant, and refuses it (403
// tenant_read_only) when the tenant is read-only, but on the operations its
// API spec marks x-tenant-read-only: allowed. It is on while the
// registry's contract has ReadOnly.

// tenantGate reports whether the gate is on: the registry's contract
// declares ReadOnly. When the registry is no module any more (removed or
// renamed), whether it was on at the last sync, so that making another the
// registry keeps it on.
func (p *project) tenantGate() (bool, error) {
	if p.tenant == "" || p.registry == "" {
		return false, nil
	}
	if !p.isModule(p.registry) {
		src, err := os.ReadFile(p.file("internal", "root", "platform_gen.go"))
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return bytes.Contains(src, []byte("a.GateWrites(")), err
	}
	return serviceHas(p.moduleFile(p.registry, p.registry+".go"), "ReadOnly")
}

// enableTenantGate turns the gate on: the registry's contract gets
// ReadOnly, its app a stub of it and a test that fails until it is
// implemented.
func (p *project) enableTenantGate() error {
	tenant, err := p.tenancyName()
	if err != nil {
		return err
	}
	if tenant == "" {
		return fmt.Errorf("the tenant gate keeps read-only tenants from being changed: enable tenancy first (scaffold enable tenancy <name>)")
	}
	registry, err := p.tenantRegistry()
	if err != nil {
		return err
	}
	switch {
	case registry == "":
		return fmt.Errorf("the registry module says which %ss are read-only: make one the registry first (scaffold tenants <module>)", tenant)
	case !p.isModule(registry):
		return registryGone(tenant, registry)
	case !p.openapi():
		return fmt.Errorf("the API spec marks the writes that stay open while a %s is read-only (x-tenant-read-only): enable openapi first (scaffold enable openapi)", tenant)
	}
	p.tenant, p.registry = tenant, registry
	if on, err := p.tenantGate(); err != nil || on {
		if err == nil {
			err = fmt.Errorf("the tenant gate is on already: module %s's contract has ReadOnly", registry)
		}
		return err
	}
	if err := p.addReadOnly(registry); err != nil {
		return err
	}
	return p.sync()
}

// registryGone is the error of a project whose registry is no module.
func registryGone(tenant, registry string) error {
	return fmt.Errorf("the module listing the %ss, %s (internal/root/tenants_gen.go), does not exist: make another the registry with scaffold tenants <module>",
		tenant, registry)
}

// addReadOnly gives module m's contract ReadOnly, and its app a stub and a
// test, unless it has them.
func (p *project) addReadOnly(m string) error {
	d := data{Imp: p.modPath, M: m, Tenant: p.tenant}
	if err := p.addServiceMethod(p.moduleFile(m, m+".go"), "ReadOnly", "read_only_method", tmplReadOnlyMethod, d); err != nil {
		return err
	}
	appDir := p.moduleFile(m, "internal", "app")
	has, err := hasServiceMethod(appDir, "ReadOnly")
	if err != nil || has {
		return err
	}
	if err := p.create(filepath.Join(appDir, "readonly.go"), "readonly", tmplReadOnlyStub, d); err != nil {
		return err
	}
	return p.create(filepath.Join(appDir, "readonly_test.go"), "readonly_test", tmplReadOnlyTest, d)
}

const tmplReadOnlyMethod = `
	// ReadOnly returns the refusal of a change to the {{.Tenant}} id when it is
	// read-only (frozen until it pays, suspended, under a legal hold), nil
	// when it is writable. The root asks it before every request that may
	// write in a {{.Tenant}} and answers the request with the refusal, but on
	// the operations the API spec marks x-tenant-read-only: allowed
	// (scaffold tenant-gate).
	ReadOnly(ctx context.Context, id uuid.UUID) error
`

const tmplReadOnlyStub = `package app

import (
	"context"
	"uuid"
)

// ReadOnly returns the refusal of a change to the {{.Tenant}}, nil when it
// is writable (see the contract): problem.ErrTenantReadOnly (403
// tenant_read_only), or a refusal of the contract's own saying why (an
// unpaid plan's problem.PaymentRequired). The root asks it before every
// request that may write in a {{.Tenant}}: keep it to one quick read, of a
// table the store declares in GlobalTables. Until it says, every {{.Tenant}}
// is writable, and readonly_test.go fails.
func (s *Service) ReadOnly(ctx context.Context, id uuid.UUID) error {
	return nil
}
`

const tmplReadOnlyTest = `package app

import "testing"

// TestReadOnly fails until ReadOnly says which {{.Tenant}}s are read-only:
// replace it with a test that freezes a {{.Tenant}} and finds it read-only,
// and another writable.
func TestReadOnly(t *testing.T) {
	t.Fatal("ReadOnly (readonly.go) is the stub scaffold tenant-gate wrote: every {{.Tenant}} is writable until it says which are not")
}
`
