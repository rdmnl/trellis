package main

// Files the developer owns: scaffold creates them once, or appends one
// declaration to them, and never touches them again.

const tmplMain = `// Command {{.Service}} runs the service. Everything it does is in
// internal/root and the modules.
package main

import (
	"os"

	"{{.Imp}}/internal/root"
)

func main() { os.Exit(root.Main()) }
`

const tmplContract = `// Package {{.M}} is the contract of the {{.M}} module: everything other
// modules, and the module's own transports, may know about it.
//
// A contract holds only what could cross a network: data types, constants,
// sentinel errors, events (events.go) and the Service interface. It declares
// no function; its types' methods are only Error, String, Format, GoString,
// LogValue, IsZero, Equal, Is, As, Unwrap and the Marshal/Unmarshal/Append
// ones. It imports only kernel.
package {{.M}}

// Service is what the {{.M}} module does for others. Every method takes a
// context.Context first and returns an error last; its other parameters and
// results are data types of this contract or of kernel.
type Service interface {
	// Add the module's operations here; implement them in internal/app.
}
`

const tmplDomain = `// Package domain holds the {{.M}} module's business types and rules:
// entities, value objects, validation and state changes. It does no I/O and
// imports only kernel and the module's own contract.
package domain
`

const tmplService = `// Package app holds the {{.M}} module's use cases (service.go), the ports
// they work through (ports.go, ports_gen.go) and its reactions to other
// modules' events (handlers.go).
package app

import "{{.Imp}}/internal/modules/{{.M}}"

// Service implements {{.M}}.Service. Each method validates its input with the
// domain, works through s.ports, and returns the contract's types and
// sentinel errors.
type Service struct {
	ports Ports
}

var _ {{.M}}.Service = (*Service)(nil)

// NewService returns a Service working through ports. The assembly builds it.
func NewService(ports Ports) *Service {
	return &Service{ports: ports}
}
`

const tmplPorts = `package app

// This file declares the module's ports: the interfaces the Service needs
// from outside the module. scaffold adds one when it adds an adapter;
// add to it the methods the Service needs, and implement them in that
// adapter. Ports (ports_gen.go) has one field per port.
`

const tmplStorePort = `// Store keeps the {{.M}} module's data. The store adapter implements it.
type Store interface {
	// Add the methods the Service needs (Save, Get, ...).
}
`

const tmplDepPort = `// {{exported .To}} is what the {{.M}} module needs from the {{.To}} module, in
// this module's own terms. The {{.To}}client adapter implements it by calling
// {{.To}}.Service.
type {{exported .To}} interface {
	// Add the methods the Service needs.
}
`

const tmplHTTPAPI = `// Package httpapi serves the {{.M}} module's contract over HTTP/JSON. A
// handler decodes the request with httpjson.Decode, calls {{.M}}.Service,
// and answers any error with httpjson.Fail: a refusal the contract declares
// gets its kind's status and its code, anything else a logged 500.
//
// Errors and logging: go tool scaffold docs errors.{{if .Auth}} Who may call
// a route: go tool scaffold docs auth.{{end}}
package httpapi

import (
	"log/slog"
	"net/http"

	"{{.Imp}}/internal/modules/{{.M}}"
)

// Handler serves the {{.M}} module's endpoints.
type Handler struct {
	svc    {{.M}}.Service
	logger *slog.Logger
}

// New returns a Handler serving svc, logging the errors a client cannot act
// on to logger.
func New(svc {{.M}}.Service, logger *slog.Logger) *Handler {
	return &Handler{svc: svc, logger: logger}
}

// Register adds the module's routes to mux, as "METHOD /path" patterns.
{{- if .Auth}} Each
// says who may call it: auth.Required, with the scopes it needs;
// auth.Public, for anyone, a caller or not; or auth.Anonymous, for a route
// that reads no credential of the service's (signing in, a webhook).
func (h *Handler) Register(mux *http.ServeMux) {
	// mux.Handle("GET /{{.M}}/{id}", auth.Required(http.HandlerFunc(h.get), {{.M}}.ScopeRead))
}
{{- else}}
func (h *Handler) Register(mux *http.ServeMux) {
	// mux.HandleFunc("GET /{{.M}}/{id}", h.get)
}
{{- end}}
`

const tmplStore = `// Package store implements the {{.M}} module's Store port.
package store

import "{{.Imp}}/internal/modules/{{.M}}/internal/app"

// Store is the {{.M}} module's app.Store.
type Store struct{}

var _ app.Store = (*Store)(nil)

// New returns an empty Store.
func New() *Store {
	return &Store{}
}
`

const tmplClient = `// Package {{.To}}client implements the {{.M}} module's {{exported .To}} port by
// calling the {{.To}} module through its contract. It only forwards and
// converts: no business rule belongs here.
package {{.To}}client

import (
	"{{.Imp}}/internal/modules/{{.M}}/internal/app"
	"{{.Imp}}/internal/modules/{{.To}}"
)

// Client is the {{.M}} module's app.{{exported .To}}, backed by {{.To}}.Service.
type Client struct {
	svc {{.To}}.Service
}

var _ app.{{exported .To}} = (*Client)(nil)

// New returns a Client calling svc.
func New(svc {{.To}}.Service) *Client {
	return &Client{svc: svc}
}
`

const tmplEventsFile = `package {{.M}}

// This file declares the {{.M}} module's events: one struct type per event,
// and nothing else. The app publishes them through its Events port
// (ports_gen.go); other modules receive them on the platform event bus.
`

const tmplEvent = `// {{.Ev}} is an event of the {{.M}} module. Say when it is published; keep
// its fields data.
type {{.Ev}} struct {
	// Add the event's fields.
}
`

const tmplSubscriber = `package {{.From}}events

import (
	"{{.Imp}}/internal/modules/{{.From}}"
	"{{.Imp}}/internal/modules/{{.M}}/internal/app"
)

// convert{{.Ev}} turns {{.From}}.{{.Ev}} into what the {{.M}} module's app
// needs, so that the app never depends on the {{.From}} contract. It only
// converts; subscribe_gen.go has the app handle the result.
func convert{{.Ev}}(e {{.From}}.{{.Ev}}) app.{{exported .From}}{{.Ev}} {
	return app.{{exported .From}}{{.Ev}}{}
}
`

const tmplHandlersFile = `package app

import "context"

// This file holds the Service's reactions to other modules' events. Each
// handler takes this module's own input type; the subscriber adapter converts
// the event into it.
`

const tmplHandler = `// {{exported .From}}{{.Ev}} is what the {{.M}} module needs to know when the
// {{.From}} module publishes {{.Ev}}.
type {{exported .From}}{{.Ev}} struct {
	// Add the fields this module needs.
}

// Handle{{exported .From}}{{.Ev}} reacts to the {{.From}} module's {{.Ev}}. It
// runs after the publisher's transaction, maybe more than once: keep it
// idempotent. With postgres, an error has it retried later, with backoff.
func (s *Service) Handle{{exported .From}}{{.Ev}}(ctx context.Context, e {{exported .From}}{{.Ev}}) error {
	return nil
}
`
