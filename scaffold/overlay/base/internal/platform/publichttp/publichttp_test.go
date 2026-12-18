package publichttp_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/publichttp"
)

func TestRefused(t *testing.T) {
	for _, c := range []struct {
		addr    string
		refused bool
	}{
		{"127.0.0.1", true},
		{"127.8.9.10", true},
		{"::1", true},
		{"10.1.2.3", true},
		{"172.16.0.1", true},
		{"192.168.1.1", true},
		{"169.254.169.254", true}, // the cloud's metadata service
		{"fd00:ec2::254", true},   // AWS's IPv6 metadata service
		{"100.100.100.200", true}, // Alibaba's metadata service
		{"fe80::1", true},
		{"0.0.0.0", true},
		{"::", true},
		{"224.0.0.1", true},
		{"ff02::1", true},
		{"255.255.255.255", true},
		{"::ffff:127.0.0.1", true}, // IPv4-mapped loopback
		{"::ffff:10.0.0.1", true},
		{"64:ff9b::a00:1", true}, // NAT64 of 10.0.0.1
		{"2002:a00:1::1", true},  // 6to4 of 10.0.0.1
		{"192.0.2.1", true},
		{"8.8.8.8", false},
		{"93.184.215.14", false},
		{"2606:4700:4700::1111", false},
		{"::ffff:8.8.8.8", false},
	} {
		if got := publichttp.Refused(netip.MustParseAddr(c.addr)); got != c.refused {
			t.Errorf("Refused(%s) = %v, want %v", c.addr, got, c.refused)
		}
	}
}

// TestClientRefusesInnerAddresses: the check is made where the client
// connects, after resolution: a loopback server is refused by its address
// and by a name that resolves to it.
func TestClientRefusesInnerAddresses(t *testing.T) {
	var reached atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached.Store(true) }))
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	client := publichttp.Client(5 * time.Second)
	for _, target := range []string{srv.URL, "http://localhost:" + u.Port()} {
		resp, err := client.Get(target)
		if err == nil {
			_ = resp.Body.Close()
		}
		if !errors.Is(err, publichttp.ErrRefused) {
			t.Errorf("GET %s = %v, want ErrRefused", target, err)
		}
	}
	if reached.Load() {
		t.Error("the client reached a loopback server")
	}
}

// TestClientUsesNoProxy: a proxy from the environment is not used (it
// would be connected to, and checked, instead of the URL's host).
func TestClientUsesNoProxy(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://8.8.8.8:3128")
	t.Setenv("HTTPS_PROXY", "http://8.8.8.8:3128")
	resp, err := publichttp.Client(5 * time.Second).Get("http://127.0.0.1:9/")
	if err == nil {
		_ = resp.Body.Close()
	}
	if !errors.Is(err, publichttp.ErrRefused) {
		t.Errorf("GET through an environment proxy = %v, want the URL's own address refused", err)
	}
}
