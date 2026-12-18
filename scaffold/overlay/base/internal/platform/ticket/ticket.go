// Package ticket seals tickets: short strings a module hands to the
// outside (a link's token, a job's ID at a broker, a payment provider's
// metadata) that bring its work back, later, to the tenant it was in when
// it sealed them. Work that arrives in no tenant, or in another (a webhook,
// a browser following a link, a message from a broker), opens the ticket
// it carries and runs in the ticket's tenant, with no Restricted entry of
// the module's own: a module can only come back to a tenant the service
// put in a ticket itself, never to one an outside value merely names.
//
// A ticket is sealed (AES-256-GCM) with a key derived for its module, and
// bound to a purpose: it opens only in that module, for that purpose, so a
// download link's ticket is no webhook's. Its tenant, expiry and data are
// encrypted, not only signed: a ticket says nothing to whoever holds it.
// It is valid until it expires, or for good (SealLasting); whatever else
// may end it (a revoked link, a used invitation) is the module's to check,
// in its tenant, once the ticket is open.
//
// The keys are TICKET_KEYS: the first seals, every one opens, so a new key
// is put first and an old one dropped once no ticket it sealed must open
// any more (a lasting ticket never expires).
package ticket

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"uuid"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/tenant"
)

// ErrNoTenant is returned by Seal when its context names no tenant.
var ErrNoTenant = errors.New("ticket: the context names no " + tenant.Name)

// MaxLen is the length of the longest string Open reads; a longer one is
// ErrInvalid. A ticket is 71 characters, plus 4/3 of its data's length.
const MaxLen = 4096

const (
	keySize   = 32 // AES-256
	version   = 1
	header    = 1 + 16 + 8 // version, tenant ID, expiry
	nonceSize = 12
)

// Keys are the service's keys for tickets: the first seals, every one
// opens.
type Keys struct {
	secrets [][]byte
}

// ParseKeys reads TICKET_KEYS: keys separated by commas, each 32 random
// bytes in base64 (standard or URL alphabet, padded or not), such as
// openssl rand -base64 32 writes.
func ParseKeys(s string) (*Keys, error) {
	var k Keys
	for i, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, fmt.Errorf("key %d is empty", i+1)
		}
		secret, err := decodeKey(part)
		if err != nil || len(secret) != keySize {
			return nil, fmt.Errorf("key %d is not %d bytes in base64 (openssl rand -base64 %d)", i+1, keySize, keySize)
		}
		if slices.ContainsFunc(k.secrets, func(s []byte) bool { return string(s) == string(secret) }) {
			return nil, fmt.Errorf("key %d is listed twice", i+1)
		}
		k.secrets = append(k.secrets, secret)
	}
	return &k, nil
}

func decodeKey(s string) ([]byte, error) {
	s = strings.TrimRight(s, "=")
	if strings.ContainsAny(s, "-_") {
		return base64.RawURLEncoding.DecodeString(s)
	}
	return base64.RawStdEncoding.DecodeString(s)
}

// For returns the tickets of module m: those it seals open in it alone.
// The root gives each module that seals tickets its own.
func (k *Keys) For(module string) *Tickets {
	return &Tickets{module: module, secrets: k.secrets, now: time.Now}
}

// Tickets seals and opens one module's tickets.
type Tickets struct {
	module  string
	secrets [][]byte // TICKET_KEYS, the first sealing
	now     func() time.Time
}

// aead returns the cipher of the module's tickets under secret: its key
// derived for the module (HKDF-SHA256), so no two modules share one.
func (t *Tickets) aead(secret []byte) (cipher.AEAD, error) {
	key, err := hkdf.Key(sha256.New, secret, nil, "trellis ticket key: "+t.module, keySize)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// Seal returns a ticket bringing work back to ctx's tenant, for purpose,
// carrying data (an object's key, an attempt's ID; nil for none), valid
// for ttl. Without a tenant in ctx it returns ErrNoTenant: a ticket is for
// the tenant its sealer is in.
func (t *Tickets) Seal(ctx context.Context, purpose string, data []byte, ttl time.Duration) (string, error) {
	if ttl <= 0 {
		return "", fmt.Errorf("ticket: Seal of %q with a ttl of %s: give a positive one, or use SealLasting", purpose, ttl)
	}
	return t.seal(ctx, purpose, data, t.now().Add(ttl).Unix())
}

// SealLasting is Seal for a ticket that never expires: one kept outside
// the service for as long as what it names (a subscription's metadata at a
// payment provider). It opens while its key is among TICKET_KEYS.
func (t *Tickets) SealLasting(ctx context.Context, purpose string, data []byte) (string, error) {
	return t.seal(ctx, purpose, data, 0)
}

func (t *Tickets) seal(ctx context.Context, purpose string, data []byte, expires int64) (string, error) {
	id, ok := tenant.From(ctx)
	if !ok {
		return "", ErrNoTenant
	}
	if purpose == "" {
		return "", errors.New("ticket: Seal with no purpose")
	}
	if len(t.secrets) == 0 {
		return "", errors.New("ticket: no keys")
	}
	aead, err := t.aead(t.secrets[0])
	if err != nil {
		return "", fmt.Errorf("ticket: %w", err)
	}
	plain := make([]byte, header, header+len(data))
	plain[0] = version
	copy(plain[1:17], id[:])
	binary.BigEndian.PutUint64(plain[17:header], uint64(expires))
	plain = append(plain, data...)

	out := make([]byte, nonceSize, nonceSize+len(plain)+16)
	if _, err := rand.Read(out); err != nil {
		return "", fmt.Errorf("ticket: %w", err)
	}
	out = aead.Seal(out, out, plain, t.additional(purpose))
	if s := base64.RawURLEncoding.EncodeToString(out); len(s) <= MaxLen {
		return s, nil
	}
	return "", fmt.Errorf("ticket: %d bytes of data make a ticket longer than %d characters", len(data), MaxLen)
}

// Open returns ctx for the tenant ticket was sealed in, and its data, when
// ticket is one the module sealed for purpose: ErrInvalid otherwise, and
// ErrExpired when it was valid until a time now past. ctx keeps its caller,
// if it has one: the ticket names a tenant, not who holds it.
func (t *Tickets) Open(ctx context.Context, purpose, ticket string) (context.Context, []byte, error) {
	if purpose == "" || len(ticket) > MaxLen {
		return ctx, nil, ErrInvalid
	}
	raw, err := base64.RawURLEncoding.DecodeString(ticket)
	if err != nil || len(raw) < nonceSize+header {
		return ctx, nil, ErrInvalid
	}
	nonce, sealed := raw[:nonceSize], raw[nonceSize:]
	ad := t.additional(purpose)
	for _, secret := range t.secrets {
		aead, err := t.aead(secret)
		if err != nil {
			return ctx, nil, fmt.Errorf("ticket: %w", err)
		}
		plain, err := aead.Open(nil, nonce, sealed, ad)
		if err != nil {
			continue
		}
		if len(plain) < header || plain[0] != version {
			return ctx, nil, ErrInvalid
		}
		id := uuid.UUID(plain[1:17])
		if id == uuid.Nil() {
			return ctx, nil, ErrInvalid
		}
		if expires := int64(binary.BigEndian.Uint64(plain[17:header])); expires != 0 && !t.now().Before(time.Unix(expires, 0)) {
			return ctx, nil, ErrExpired
		}
		return tenant.With(ctx, id), plain[header:], nil
	}
	return ctx, nil, ErrInvalid
}

// additional is what a ticket is bound to besides its key: its module and
// its purpose.
func (t *Tickets) additional(purpose string) []byte {
	return []byte("trellis ticket\x00" + t.module + "\x00" + purpose)
}
