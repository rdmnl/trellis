package redact

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/problem"
)

type note struct{ Title string }

type owner string

func (o owner) String() string { return "Sara Al Harbi" }

const id = "0193e0b1-6e2c-7c4a-9f3e-2d1c0b9a8f7e"

// TestLogOutsideTheRegion: a text, a number, an ID or a time is sent only
// under a key known to be safe, and only when it looks as that key's values
// do; nothing that writes itself is.
func TestLogOutsideTheRegion(t *testing.T) {
	keys, err := NewKeys("order_id", "customer.tier")
	if err != nil {
		t.Fatal(err)
	}
	p := Policy{Keys: keys}
	for _, c := range []struct {
		key  string
		v    any
		want any
	}{
		// Not on the list.
		{"title", "Q3 plan", "[text]"},
		{"phone", 971501234567, "[number]"},
		{"user_id", id, "[uuid]"},
		{"user_id", uuid.MustParse(id), "[uuid]"},
		{"born", time.Date(1990, 1, 1, 0, 0, 0, 0, time.UTC), "[time]"},
		// Always sent.
		{"retry", true, true},
		{"wait", time.Second, time.Second},
		{"why", problem.Code("out_of_stock"), "out_of_stock"},
		{"why", problem.Reason("no_stock"), "no_stock"},
		{"why", problem.Code("Sara Al Harbi"), "[text]"},
		{"nothing", nil, nil},
		// On the list.
		{"route", "/orders/{id}", "/orders/{id}"},
		{"attempt", 3, int64(3)},
		{"attempt", "Sara", "[text]"},
		{"method", "GET", "GET"},
		{"method", "SARA", "_OTHER"},
		{"status", 409, int64(409)},
		{"status", "paid", "paid"},
		{"status", "Sara Al Harbi", "[text]"},
		// The service's own.
		{"order_id", id, id},
		{"order_id", uuid.MustParse(id), id},
		{"order_id", 42, int64(42)},
		{"g.order_id", 42, int64(42)},
		{"customer.tier", "gold", "gold"},
		{"tier", "gold", "[text]"},
		// request_id is the client's to choose: a UUID or a trace ID alone.
		{"request_id", id, id},
		{"request_id", "4bf92f3577b34da6a3ce929d0e0e4736", "4bf92f3577b34da6a3ce929d0e0e4736"},
		{"request_id", "0501234567", "[text]"},
		{"request_id", "Sara-Al-Harbi", "[text]"},
		// Never, even under a key on the list.
		{"order_id", note{"Q3 plan"}, "[text]"},
		{"order_id", map[string]string{"a": "b"}, "[text]"},
		{"order_id", []string{"Sara"}, "[text]"},
		{"order_id", []byte("Sara"), "[text]"},
		{"order_id", owner("x"), "[text]"},
		{"reason", "sk-example-0123456789abcdef", "[text]"},
		{"order_id", "sara@example.com", "[text]"},
	} {
		if got, ok := p.Log(c.key, slog.AnyValue(c.v)); !ok || got != c.want {
			t.Errorf("%s=%v is sent as %#v, %t; want %#v", c.key, c.v, got, ok, c.want)
		}
	}
	for _, key := range []string{"path", "invites.path", "gen_ai.input.messages", "url.full", "client.address"} {
		if got, ok := p.Log(key, slog.StringValue("x")); ok {
			t.Errorf("%s is sent as %v, want it removed", key, got)
		}
	}
}

// TestNames: a key that holds a name the code gives sends nothing else, so
// words a person wrote do not leave under it.
func TestNames(t *testing.T) {
	for _, key := range []string{"code", "reason", "kind", "event", "module", "job", "check"} {
		for v, sent := range map[string]bool{
			"orders.OrderPaid": true, "out_of_stock": true, "send-receipt": true, strings.Repeat("a", 64): true,
			"Sara Al Harbi": false, "سارة": false, "+971501234567": false, "0501234567": false, "a@b.example": false,
			"": false, strings.Repeat("a", 65): false, "a/b": false, "a\n": false,
		} {
			want := "[text]"
			if sent {
				want = v
			}
			if got, _ := (Policy{}).Log(key, slog.StringValue(v)); got != want {
				t.Errorf("%s=%q is sent as %v, want %s", key, v, got, want)
			}
		}
	}
}

// TestHostOfOutgoingCalls: the host of a call the service makes is sent;
// that of a request it serves, which the client chose, is not.
func TestHostOfOutgoingCalls(t *testing.T) {
	const client, server = Outgoing(true), Outgoing(false)
	for _, h := range []string{"api.example.com", "10.0.0.7", "::1", "[::1]:80", "localhost:8080"} {
		if got, _ := (Policy{}).Span("server.address", h, client); got != h {
			t.Errorf("an outgoing call's host %s is sent as %v", h, got)
		}
		if got, _ := (Policy{}).Span("server.address", h, server); got != "[text]" {
			t.Errorf("a served request's host %s is sent as %v", h, got)
		}
		if (Policy{}).Metric("server.address", h, server) || !(Policy{}).Metric("server.address", h, client) {
			t.Errorf("host %s: want it on the metrics of outgoing calls alone", h)
		}
	}
	if got, _ := (Policy{}).Span("server.address", "Sara Al Harbi", client); got != "[text]" {
		t.Errorf("a host that is none is sent as %v", got)
	}
	if got, _ := (Policy{}).Log("host", slog.StringValue("shop.example.com")); got != "[text]" {
		t.Errorf("a log's host is sent as %v", got)
	}
}

// TestInTheRegion: texts are sent whole but scrubbed, and never a path.
func TestInTheRegion(t *testing.T) {
	p := Policy{InRegion: true}
	for _, c := range []struct {
		key  string
		v    any
		want any
	}{
		{"title", "Q3 plan for sara@example.com", "Q3 plan for [email]"},
		{"phone", int64(971501234567), int64(971501234567)},
		{"why", "GET /reports/opened/s3cret", "GET /[redacted]"},
		{"route", "/reports/opened/{token}", "/reports/opened/{token}"},
		{"url.full", "https://api.example.com/hooks/s3cret?a=b", "https://api.example.com/[redacted]"},
		{"gen_ai.input.messages", "hello", "hello"},
		{"password", "hunter2", "[redacted]"},
		{"note", note{"Q3 plan"}, "{Title:Q3 plan}"},
	} {
		if got, ok := p.Log(c.key, slog.AnyValue(c.v)); !ok || got != c.want {
			t.Errorf("%s=%v is sent as %#v, %t; want %#v", c.key, c.v, got, ok, c.want)
		}
	}
	for _, key := range []string{"path", "g.path", "url.path", "url.query"} {
		if got, ok := p.Log(key, slog.StringValue("/reports/opened/s3cret")); ok {
			t.Errorf("%s is sent as %v, want it removed", key, got)
		}
	}
}

// TestNewKeys: a service cannot allow what never leaves the region.
func TestNewKeys(t *testing.T) {
	for _, key := range []string{"path", "url.path", "url.query", "url.full", "client.address", "user_agent.original",
		"gen_ai.input.messages", "gen_ai.output.messages", "password", "Access-Token", "", "a b"} {
		if _, err := NewKeys("order_id", key); err == nil {
			t.Errorf("key %q is allowed", key)
		}
	}
}

// TestMessage: a library's message is replaced outside the region; the
// service's own is a constant, and sent.
func TestMessage(t *testing.T) {
	var got string
	var beside []slog.Attr
	var policy Policy
	h := Library(messages(func(ctx context.Context, m string) { got, beside = policy.Message(ctx, m) }), "river")
	logger := slog.New(h).With("a", 1).WithGroup("g")
	logger.Error("Sara Al Harbi")
	if got != "river log" || len(beside) != 1 || beside[0].Value.String() != "[text]" {
		t.Errorf("a library's message is sent as %q with %v", got, beside)
	}
	policy.InRegion = true
	logger.Error("Sara Al Harbi at /a/b")
	if got != "Sara Al Harbi at /[redacted]" {
		t.Errorf("a library's message is sent as %q in the region", got)
	}
	if got, _ := (Policy{}).Message(t.Context(), "GET /readyz fails"); got != "GET /readyz fails" {
		t.Errorf("the service's message is sent as %q", got)
	}
}

// messages is a handler that hands each record's message to itself.
type messages func(context.Context, string)

func (messages) Enabled(context.Context, slog.Level) bool { return true }
func (m messages) Handle(ctx context.Context, r slog.Record) error {
	m(ctx, r.Message)
	return nil
}
func (m messages) WithAttrs([]slog.Attr) slog.Handler { return m }
func (m messages) WithGroup(string) slog.Handler      { return m }
