package redact

import "testing"

// TestScrub: what leaves for Sentry keeps no URL path, query or user info,
// no email and no token, and the rest as it is.
func TestScrub(t *testing.T) {
	const jwt = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U"
	for in, want := range map[string]string{
		// URLs: scheme, host and port, whatever the scheme, quoted or not.
		`Get "https://zoom.us/j/123?pwd=secret": EOF`:            `Get "https://zoom.us/[redacted]": EOF`,
		`Get \"https://zoom.us/j/123?pwd=secret\": EOF`:          `Get \"https://zoom.us/[redacted]\": EOF`,
		"dial wss://media.example.com:8443/rooms/42#frag failed": "dial wss://media.example.com:8443/[redacted] failed",
		"ws://10.0.0.7:9000/socket":                              "ws://10.0.0.7:9000/[redacted]",
		"postgres://app:hunter2@db.internal:5432/shop?sslmode=x": "postgres://db.internal:5432/[redacted]",
		"https://user@example.com":                               "https://example.com",
		"see https://example.com/a/b).":                          "see https://example.com/[redacted]).",
		"POST 'http://[::1]:8080/v1/x?token=abc'":                "POST 'http://[::1]:8080/[redacted]'",
		"https://api.example.com/ is down":                       "https://api.example.com/ is down",
		"https://api.example.com: connection refused":            "https://api.example.com: connection refused",
		// Emails.
		"no account for Jane.Doe+x@mail.example.co.uk, retried": "no account for [email], retried",
		"mailto:bob@example.com":                                "mailto:[email]",
		// Tokens.
		"Authorization: Bearer abc123.def-456_ghi": "Authorization: Bearer [token]",
		"invalid token " + jwt:                     "invalid token [token]",
		"cookie=" + jwt + "; Path=/":               "cookie=[token]; Path=/",
		"key sk-example-0123456789abcdef is":       "key [token] is",
		"dial user=app password=hunter2 host=db":   "dial user=app password=[token] host=db",
		`{"api_key": "abc123", "n": 1}`:            `{"api_key": "[token]", "n": 1}`,
		"Basic dXNlcjpwYXNz":                       "Basic [token]",
		// Paths and queries with no URL around them.
		"no route serves GET /reports/opened/s3cret": "no route serves GET /[redacted]",
		`parse "/cb?code=abc&state=x": bad`:          `parse "/[redacted]": bad`,
		"redirected with ?code=abc&state=x":          "redirected with ?[redacted]",
		// Kept.
		"invalid token: expired":                                   "invalid token: expired",
		"application/json and 1/2 and":                             "application/json and 1/2 and",
		"load order: not found":                                    "load order: not found",
		"dial tcp: lookup db.shop.svc.cluster.local: no such host": "dial tcp: lookup db.shop.svc.cluster.local: no such host",
		"listen tcp 256.0.0.1:1: bind":                             "listen tcp 256.0.0.1:1: bind",
		"bearer token missing":                                     "bearer token missing",
		"4bf92f3577b34da6a3ce929d0e0e4736":                         "4bf92f3577b34da6a3ce929d0e0e4736",
		"0193e0b1-6e2c-7c4a-9f3e-2d1c0b9a8f7e":                     "0193e0b1-6e2c-7c4a-9f3e-2d1c0b9a8f7e",
		"":                                                         "",
	} {
		if got := Scrub(in); got != want {
			t.Errorf("Scrub(%q)\n= %q\nwant %q", in, got, want)
		}
	}
}
