package auth

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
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
	// kept are set with the keys it had that the issuer now serves broken
	// (keepBroken): the first whose time has not come is used in its place.
	kept []keptKeys

	// Of the fetches, which run makes one at a time: when each key ID last
	// came with a key the service can use, and the unusable keys last logged.
	usable map[string]time.Time
	warned string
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
	for _, kept := range k.kept {
		if time.Now().Before(kept.until) {
			return kept.set
		}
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
	set, unusable, err := verifyingKeys(parsed)
	if err != nil {
		return err
	}
	kept := k.keepBroken(ctx, set, unusable)
	k.mu.Lock()
	k.set, k.loaded, k.kept = set, time.Now(), kept
	k.mu.Unlock()
	return nil
}

// keptKeys is a key set used in place of the fetched one until a time.
type keptKeys struct {
	set   jwk.Set
	until time.Time
}

// keepBroken logs the keys of the fetched set that the service cannot use,
// when they are not those it last logged. It returns set with the key it has
// under the ID of each: the issuer still lists that ID, so it has not taken
// the key back. Such a key lasts k.last from when it last came whole: there
// is a set for each time one ends, soonest first, without those that ended.
func (k *keySource) keepBroken(ctx context.Context, set jwk.Set, unusable []error) []keptKeys {
	now, old := time.Now(), k.current()
	usable := map[string]time.Time{}
	for i := range set.Len() {
		key, _ := set.Key(i)
		if kid, ok := key.KeyID(); ok {
			usable[kid] = now
		}
	}
	type keptKey struct {
		key   jwk.Key
		until time.Time
	}
	var keep []keptKey
	var texts []string
	for _, err := range unusable {
		texts = append(texts, err.Error())
		var bad *unusableKeyError
		if !errors.As(err, &bad) || bad.kid == "" || old == nil {
			continue
		}
		since, had := k.usable[bad.kid]
		_, whole := usable[bad.kid]
		key, ok := old.LookupKeyID(bad.kid)
		if whole || !had || !ok || !now.Before(since.Add(k.last)) {
			continue
		}
		usable[bad.kid] = since
		keep = append(keep, keptKey{key, since.Add(k.last)})
	}
	k.usable = usable
	slices.SortFunc(keep, func(a, b keptKey) int { return a.until.Compare(b.until) })
	var out []keptKeys
	for i := range keep {
		with := jwk.NewSet()
		add := func(key jwk.Key) {
			if err := with.AddKey(key); err != nil { // only for a key it has
				k.logger.WarnContext(ctx, "auth: keep the issuer's key", "error", err)
			}
		}
		for j := range set.Len() {
			key, _ := set.Key(j)
			add(key)
		}
		for _, kept := range keep[i:] {
			add(kept.key)
		}
		out = append(out, keptKeys{with, keep[i].until})
	}

	slices.Sort(texts) // the issuer's order may change
	text := strings.Join(texts, "\n")
	if text != "" && text != k.warned {
		k.logger.WarnContext(ctx, "auth: the issuer has keys the service cannot use", "url", k.url, "error", text)
	}
	k.warned = text
	return out
}
