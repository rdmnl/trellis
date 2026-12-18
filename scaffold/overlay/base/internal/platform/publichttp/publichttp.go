// Package publichttp calls URLs the service does not choose: a customer's
// webhook endpoint, an image to fetch by its URL. Such a URL may name, or
// resolve to, an address inside the service's network: the cloud's metadata
// service (169.254.169.254), a database, an admin port on localhost. Its
// Client reaches public addresses only.
//
// The check is made on each address the client connects to, after DNS
// resolution, and not on the URL: a host name that resolves to a private
// address, a DNS answer that changes between a check and the connection,
// and a redirect to an inner address are all refused. The client uses no
// proxy (a proxy would be connected to instead, and checked instead of the
// URL's host), and sends no trace context: the endpoint is not the
// service's, so its trace stays the service's own.
//
// Call services the project chooses (a payment provider, its own other
// services) with telemetry.HTTPClient.
package publichttp

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/propagation"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/telemetry"
)

// ErrRefused is returned, wrapped, by a request to an address that is not
// public.
var ErrRefused = errors.New("publichttp: not a public address")

// maxRedirects bounds the redirects a request follows.
const maxRedirects = 3

// Client returns a client that reaches only public addresses (Refused).
// A request gives up after timeout. Each request is a client span named
// after its method and host, the credentials in its query redacted
// (telemetry.Transport).
func Client(timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second, Control: control}
	transport := &http.Transport{
		Proxy:                 nil,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
	}
	return &http.Client{
		Timeout: timeout,
		Transport: telemetry.Transport(transport,
			otelhttp.WithPropagators(propagation.NewCompositeTextMapPropagator())),
		CheckRedirect: func(_ *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return fmt.Errorf("publichttp: more than %d redirects", maxRedirects)
			}
			return nil
		},
	}
}

// control refuses a connection to an address that is not public. The
// dialer calls it with the address it resolved, for every address it
// tries.
func control(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("%w: %s", ErrRefused, address)
	}
	if Refused(ap.Addr()) {
		return fmt.Errorf("%w: %s", ErrRefused, ap.Addr())
	}
	return nil
}

// notPublic are the address blocks Refused refuses beyond what netip
// classifies: shared, reserved and documentation blocks, and IPv6 blocks
// that carry an IPv4 address inside (which may be a private one).
var notPublic = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),       // "this network"
	netip.MustParsePrefix("100.64.0.0/10"),   // shared address space (carrier NAT; a cloud's metadata at 100.100.100.200)
	netip.MustParsePrefix("192.0.0.0/24"),    // IETF protocol assignments
	netip.MustParsePrefix("192.0.2.0/24"),    // documentation
	netip.MustParsePrefix("192.88.99.0/24"),  // 6to4 relay anycast
	netip.MustParsePrefix("198.18.0.0/15"),   // benchmarking
	netip.MustParsePrefix("198.51.100.0/24"), // documentation
	netip.MustParsePrefix("203.0.113.0/24"),  // documentation
	netip.MustParsePrefix("240.0.0.0/4"),     // reserved, and the broadcast address
	netip.MustParsePrefix("::/96"),           // IPv4-compatible (deprecated)
	netip.MustParsePrefix("64:ff9b::/96"),    // NAT64
	netip.MustParsePrefix("64:ff9b:1::/48"),  // local NAT64
	netip.MustParsePrefix("100::/64"),        // discard
	netip.MustParsePrefix("2001::/32"),       // Teredo
	netip.MustParsePrefix("2001:db8::/32"),   // documentation
	netip.MustParsePrefix("2002::/16"),       // 6to4
	netip.MustParsePrefix("fec0::/10"),       // site-local (deprecated)
}

// Refused reports whether a is not a public address: loopback, private
// (10/8, 172.16/12, 192.168/16, fc00::/7, where a cloud's IPv6 metadata
// lives), link-local (169.254/16, the cloud's metadata service, fe80::/10),
// multicast, unspecified, or one of the shared, reserved and documentation
// blocks. An IPv4-mapped IPv6 address is judged as its IPv4 address.
func Refused(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsValid() || !a.IsGlobalUnicast() || a.IsPrivate() {
		return true // loopback, link-local, multicast and unspecified are not global unicast
	}
	for _, p := range notPublic {
		if p.Contains(a) {
			return true
		}
	}
	return false
}
