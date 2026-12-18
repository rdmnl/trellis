// Package tickettest gives tests tickets sealed with a key of their own.
package tickettest

import (
	"crypto/rand"
	"encoding/base64"
	"testing"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/ticket"
)

// Keys returns keys of t's own, one random key: what ConfigForTest gives
// the service.
func Keys(t testing.TB) *ticket.Keys {
	t.Helper()
	k, err := ticket.ParseKeys(NewKey())
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// For returns module's tickets under keys of t's own: an app's Tickets
// port in its tests.
func For(t testing.TB, module string) *ticket.Tickets {
	t.Helper()
	return Keys(t).For(module)
}

// NewKey returns a new random key, as TICKET_KEYS lists them.
func NewKey() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // crypto/rand.Read never returns an error
	return base64.StdEncoding.EncodeToString(b)
}
