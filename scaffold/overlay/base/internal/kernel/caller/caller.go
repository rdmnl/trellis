// Package caller says who made a request: the subject of the token the
// platform's auth middleware verified, and the scopes the token grants. The
// middleware puts the caller in the request's context; adapters and apps
// read it with From.
//
// Only the middleware sets a caller (With is restricted, rules.md rule 23);
// tests set one with authtest.WithCaller.
package caller

import (
	"context"
	"slices"
	"time"
)

// Scope is a permission a token grants, named "<module>:<name>"
// (orders:read). Each module declares its own in its contract, as typed
// constants (scaffold scope); the issuer maps a user's roles to scopes.
type Scope string

// Caller is who made a request.
type Caller struct {
	// Subject is who the token was issued to: its sub claim.
	Subject string
	// Scopes are the permissions the token grants.
	Scopes []Scope
	// Expires is when the token expires: its exp claim. A request is
	// checked once, when it starts; work that outlives it, a stream, ends
	// at Expires (sse.Serve), so the client comes back with a fresh token.
	Expires time.Time

	// The claims below are standard, and optional: empty when the token
	// does not carry them.

	// ClientID is the OAuth client the token was issued to: its client_id
	// claim (RFC 9068), or azp (OpenID Connect) when it has none. It tells
	// the person's own app from an integration or an API key acting for
	// them, which share the subject.
	ClientID string
	// Actor is who acts for Subject in a delegated token: the sub of its
	// act claim (RFC 8693), software or a support agent. Empty: Subject
	// acts itself.
	Actor string
	// SessionID is the sign-in session the token belongs to: its sid claim
	// (OpenID Connect), to end every session but this one.
	SessionID string
	// AuthTime is when Subject signed in: its auth_time claim. With
	// AuthMethods and ACR, for a step that needs a recent or a stronger
	// sign-in (RFC 9470).
	AuthTime time.Time
	// AuthMethods are how Subject signed in: its amr claim (RFC 8176:
	// "pwd", "otp", "mfa", "hwk").
	AuthMethods []string
	// ACR is the sign-in's assurance level: its acr claim.
	ACR string
}

// Delegated reports whether someone acts for Subject (Actor is set).
func (c Caller) Delegated() bool { return c.Actor != "" }

// Has reports whether c was granted scope s.
func (c Caller) Has(s Scope) bool {
	return slices.Contains(c.Scopes, s)
}

type key struct{}

// With returns ctx carrying c. Only the auth middleware calls it, once it
// has verified the request's token.
func With(ctx context.Context, c Caller) context.Context {
	c.Scopes, c.AuthMethods = slices.Clone(c.Scopes), slices.Clone(c.AuthMethods)
	return context.WithValue(ctx, key{}, c)
}

// From returns the caller ctx carries; ok is false when the request carried
// no token.
func From(ctx context.Context) (c Caller, ok bool) {
	c, ok = ctx.Value(key{}).(Caller)
	c.Scopes, c.AuthMethods = slices.Clone(c.Scopes), slices.Clone(c.AuthMethods)
	return c, ok
}

type originKey struct{}

// WithOrigin returns ctx recording subject as who started the work ctx is
// for. Only the platform calls it, when it runs a job or delivers an event
// (WithOrigin is restricted, rules.md rule 23).
func WithOrigin(ctx context.Context, subject string) context.Context {
	return context.WithValue(ctx, originKey{}, subject)
}

// Origin returns who started the work ctx is for, in a job or an event's
// handler: the subject of the request that queued the job or published the
// event, or that started the chain of jobs and events leading to it. It is
// for logs and audit, never for deciding: a job or a handler has no caller,
// so RequireCaller does not pass there, and an actor the business needs
// travels in the job or the event itself. ok is false in a request (From
// gives its caller), and in work no request started (a periodic job).
func Origin(ctx context.Context) (subject string, ok bool) {
	subject, ok = ctx.Value(originKey{}).(string)
	return subject, ok
}
