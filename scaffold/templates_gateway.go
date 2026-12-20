package main

const tmplGatewayPort = `// {{.Port}} is how the {{.M}} module reaches a service outside this one,
// in this module's own terms: what it needs done, never how (no URLs, SDK
// types or wire formats). The gateway/{{.G}} adapter implements it.
type {{.Port}} interface {
	// Add the methods the Service needs, ctx first and error last.
}
`

const tmplGateway = `// Package {{.G}} implements the {{.M}} module's {{.Port}} port: how it
// reaches a service outside this one. It turns the app's requests into the
// service's calls, and the service's answers and errors into the app's types;
// no business rule belongs here. What the outside service needs to look like
// (an email's template, a request's body) is the module's, and lives here.
//
// Read hosts and keys from the gateway's own Settings. Call an HTTP API with
// telemetry.HTTPClient, which traces each call. Technical code this module's
// gateways share (a browser driver) goes in the module's own
// internal/platform/<name>, which knows none of the module's types; code
// other modules' gateways share too (a protocol's client), in
// internal/platform. Services reached through the same client and protocol
// (two mail providers read over one IMAP client) are one gateway.
//
// What a gateway is, its New, Close and Ready: go tool scaffold docs gateways.
package {{.G}}

import (
	"log/slog"

	"{{.Imp}}/internal/modules/{{.M}}/internal/app"
)

// Settings are the gateway's own settings, read when the service builds it
// (not when a stand-in replaces it): each field from
// {{upper .M}}_{{upperSnake .G}}_<FIELD> in upper snake case (Host is
// {{upper .M}}_{{upperSnake .G}}_HOST), or the variable its env tag names
// (` + "`" + `env:"…"` + "`" + `); required unless it has a default (` + "`" + `default:"30s"` + "`" + `). The
// types and tags are a module setting's: go tool scaffold docs config.
type Settings struct {
}

// Validate checks the settings together, once each is read. An error stops
// the service from starting.
func (s Settings) Validate() error {
	return nil
}

// Gateway is the {{.M}} module's app.{{.Port}}.
type Gateway struct {
	settings Settings
	logger   *slog.Logger
}

var _ app.{{.Port}} = (*Gateway)(nil)

// New returns the Gateway, configured by its settings. When
// building it can fail (connecting, say), New returns (*Gateway, error): an
// error stops the service at start. When it holds a connection, give the
// Gateway a Close() error, called when the service stops. When whether it
// can reach its service now is worth knowing, give it Ready(ctx
// context.Context) error, which GET /readyz calls. The assembly follows what
// New, Close and Ready say.
func New(settings Settings, logger *slog.Logger) *Gateway {
	return &Gateway{settings: settings, logger: logger}
}
`

const tmplCLI = `// Package cli runs the {{.M}} module's use cases from the command line:
// <service> {{.M}} <command> [arguments], with the service's configuration
// and every module built, but nothing served and no background work (to
// try one use case locally, or for an operator's one-off task). A command
// parses its arguments, calls the app, and writes what it got to out; no
// business rule belongs here.
//
// When to write one: go tool scaffold docs processes.
package cli

import (
	"context"
	"io"
	"log/slog"

	"{{.Imp}}/internal/modules/{{.M}}/internal/app"
)

// CLI holds the {{.M}} module's commands.
type CLI struct {
	svc    *app.Service
	logger *slog.Logger
}

// New returns the module's commands, calling svc.
func New(svc *app.Service, logger *slog.Logger) *CLI {
	return &CLI{svc: svc, logger: logger}
}

// Commands are the module's commands, by name. Each parses args first (a
// flag.FlagSet named after it, with flag.ContinueOnError), reads what is
// piped to it from in, when it wants it (a secret, which is never an
// argument: others on the machine see those), and fails with the error to
// report: the binary then exits with 1, or with the code exitcode.With
// (internal/platform/exitcode) gives it. <service> {{.M}}
// <command> -h runs the command with no service (c.svc is nil) and no
// configuration, to print its flags: parse before calling c.svc.
func (c *CLI) Commands() map[string]func(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	return map[string]func(ctx context.Context, args []string, in io.Reader, out io.Writer) error{
		// "import": c.importFile, // <service> {{.M}} import -file orders.csv
	}
}
`

// jobTemplates are the named templates the jobs adapter's template calls:
// a job's arguments as Enqueue builds them, and its interval.
const jobTemplates = `{{define "jobArgs"}}{{unexported .Job.Name}}Args{Job: job{{if and .Job.Unique .D.Tenant}}, Tenant: tenantOf(ctx){{end}}}{{end}}
{{- define "jobEvery"}}{{if .Generated}}app.{{.Name}}Every{{else}}every.{{.Name}}{{end}}{{end}}`
