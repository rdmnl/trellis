package main

import (
	"fmt"
	"os"
)

// sentryModules are the Sentry SDK's modules enable sentry requires, at the
// versions this module requires (TestSentryVersions); go mod tidy brings
// the rest.
var sentryModules = []string{
	"github.com/getsentry/sentry-go@v0.50.1",
}

func (p *project) sentry() bool {
	return exists(p.file("internal", "platform", "sentry"))
}

// enableSentry turns the sentry capability on: every record logged at ERROR
// is also reported to Sentry, when SENTRY_DSN is set.
func (p *project) enableSentry() error {
	if p.sentry() {
		return fmt.Errorf("sentry is already enabled")
	}
	if err := p.checkArchtestTest(); err != nil {
		return err
	}
	if err := os.MkdirAll(p.file("internal", "platform", "sentry"), 0o755); err != nil {
		return err
	}
	if err := p.goCmd(append([]string{"get"}, sentryModules...)...); err != nil {
		return err
	}
	if err := p.sync(); err != nil {
		return err
	}
	if err := p.goCmd("mod", "tidy"); err != nil {
		return err
	}
	p.note("updated", p.file("go.mod"))
	return nil
}

// tmplSentryCheck is the archtest check of the sentry capability: no
// package but the platform's sentry package imports the Sentry SDK, so
// errors reach Sentry only by being logged.
const tmplSentryCheck = `package archtest

import (
	"strings"

	"github.com/rdmnl/trellis/archtest/engine"
)

// sentrySDK is the import path of the Sentry SDK, by prefix.
const sentrySDK = "github.com/getsentry/sentry-go"

// errorsReachSentryByLogging is the scaffold's check of the sentry
// capability: only internal/platform/sentry imports the Sentry SDK. Code
// returns its errors, what fails is logged once at ERROR, and the logger
// reports it, with its trace: no module captures errors of its own, so none
// is reported twice or without its context.
func errorsReachSentryByLogging(r *engine.Repo) []engine.Violation {
	var vs []engine.Violation
	for _, p := range r.SortedPkgs() {
		if p.Rel == "internal/platform/sentry" {
			continue
		}
		for _, f := range p.Files {
			for _, imp := range f.ImportPaths() {
				if imp.Path == sentrySDK || strings.HasPrefix(imp.Path, sentrySDK+"/") {
					vs = append(vs, engine.Violation{Rule: "scaffold-sentry", Check: "sentry", Pkg: p.Rel, Pos: r.Pos(imp.Pos),
						Msg: "imports the Sentry SDK " + imp.Path,
						Fix: "return the error; what fails is logged at ERROR (logger.ErrorContext(ctx, …)), which reports it to Sentry (go tool scaffold docs errors)"})
				}
			}
		}
	}
	return vs
}
`
