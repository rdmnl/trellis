package auth

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/lestrrat-go/jwx/v4/jwk"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/telemetry"
)

const (
	// refreshEvery is how often the issuer's keys are fetched again.
	refreshEvery = 10 * time.Minute
	// refetchAfter is the least time between two fetches: a token signed
	// with a key the service does not know has the keys fetched again, at
	// most this often, so that tokens with made-up key IDs cannot make the
	// service hammer the issuer.
	refetchAfter = time.Minute
	// fetchTimeout bounds one fetch of the keys.
	fetchTimeout = 10 * time.Second
	// maxJWKS bounds the size of the issuer's key set.
	maxJWKS = 1 << 20
	// keysLast is how long fetched keys are trusted when no fetch succeeds
	// since: an issuer that revoked a key while the service could not reach
	// it has that key refused once this has passed, rather than never.
	keysLast = 24 * time.Hour
)

// keySource holds the keys tokens are verified with: a static set, or the
// issuer's set, fetched by run.
type keySource struct {
	url    string // the issuer's JWKS URL; "" for static keys
	client *http.Client
	logger *slog.Logger
	wake   chan struct{} // asks run to fetch now: a token named an unknown key

	// How often run fetches, and how long fetched keys last; tests shorten
	// them.
	every, after, retry, last time.Duration

	mu      sync.RWMutex
	set     jwk.Set // nil until loaded
	fetched time.Time
	loaded  time.Time // when set was last fetched
}

func newStaticKeys(set jwk.Set) *keySource {
	return &keySource{set: set}
}

func newJWKSKeys(url string, logger *slog.Logger) *keySource {
	client := telemetry.HTTPClient(fetchTimeout)
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if !secureURL(req.URL) {
			return fmt.Errorf("a redirect to %s, which is not https", req.URL.Redacted())
		}
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		return nil
	}
	return &keySource{url: url, client: client, logger: logger,
		wake: make(chan struct{}, 1), every: refreshEvery, after: refetchAfter, retry: time.Second, last: keysLast}
}

// current returns the keys, or nil when none is loaded yet, or the issuer's
// were fetched longer than k.last ago.
func (k *keySource) current() jwk.Set {
	k.mu.RLock()
	defer k.mu.RUnlock()
	if !k.static() && k.set != nil && time.Since(k.loaded) > k.last {
		return nil
	}
	return k.set
}

// ready says whether tokens can be verified: ErrNoKeys while no keys are
// loaded, or the issuer's are too old to trust.
func (k *keySource) ready(context.Context) error {
	if k.current() == nil {
		return ErrNoKeys
	}
	return nil
}

// static reports whether the keys are fixed: a token's unknown key ID then
// means a wrong key, not a new one.
func (k *keySource) static() bool { return k.url == "" }

// unknownKey asks run to fetch the keys again, without waiting: a token
// named a key ID the service does not know, so the issuer may have rotated
// its keys.
func (k *keySource) unknownKey() {
	if k.static() {
		return
	}
	select {
	case k.wake <- struct{}{}:
	default:
	}
}

// run fetches the issuer's keys until ctx is done: at once, then every
// k.every, and when a token names an unknown key, at most once every
// k.after. Until the first fetch succeeds it retries with backoff, up to
// k.after apart. A failed fetch keeps the keys it had, for k.last after they
// were fetched.
func (k *keySource) run(ctx context.Context) error {
	if k.static() {
		return nil
	}
	retry := k.retry
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
		case <-k.wake:
			k.mu.RLock()
			since := time.Since(k.fetched)
			k.mu.RUnlock()
			if since < k.after {
				// Too soon: fetch when k.after has passed, unless the timer
				// fires sooner.
				timer.Reset(k.after - since)
				continue
			}
		}
		err := k.fetch(ctx)
		switch {
		case err == nil:
			retry = k.retry
			timer.Reset(k.every)
		case ctx.Err() != nil:
			return nil
		default:
			k.logger.WarnContext(ctx, "auth: fetch the issuer's keys", "url", k.url, "error", err)
			if k.current() != nil {
				timer.Reset(min(k.after, k.every))
				continue
			}
			timer.Reset(retry)
			retry = min(2*retry, k.after)
		}
	}
}

// fetch gets the issuer's key set and, when it holds a key tokens can be
// verified with, makes it current.
func (k *keySource) fetch(ctx context.Context) error {
	k.mu.Lock()
	k.fetched = time.Now()
	k.mu.Unlock()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, k.url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := k.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %s", resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxJWKS+1))
	if err != nil {
		return err
	}
	if len(body) > maxJWKS {
		return fmt.Errorf("key set larger than %d bytes", maxJWKS)
	}
	parsed, err := jwk.Parse(body)
	if err != nil {
		return fmt.Errorf("not a JWK set: %w", err)
	}
	set, err := verifyingKeys(parsed)
	if err != nil {
		return err
	}
	k.mu.Lock()
	k.set, k.loaded = set, time.Now()
	k.mu.Unlock()
	return nil
}
