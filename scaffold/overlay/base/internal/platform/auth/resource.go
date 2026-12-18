package auth

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/problem"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/httpjson"
)

// wellKnown is where a resource's metadata is served (RFC 9728): inserted
// between the host and the path of its resource identifier.
const wellKnown = "/.well-known/oauth-protected-resource"

// metadataOf returns where the metadata of resource is published, as a URL
// and as the path the service serves it at; both empty when resource is.
func metadataOf(resource string) (metadataURL, path string, err error) {
	if resource == "" {
		return "", "", nil
	}
	u, err := url.Parse(resource)
	if err != nil || !u.IsAbs() || u.Host == "" || !secureURL(u) || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return "", "", errors.New("AUTH_RESOURCE: not an https URL with no query or fragment (http only on localhost, 127.0.0.1 or ::1)")
	}
	path = wellKnown + strings.TrimSuffix(u.EscapedPath(), "/")
	return u.Scheme + "://" + u.Host + path, path, nil
}

// resourceMetadata is the protected resource's metadata (RFC 9728): what a
// client, an MCP client say, reads to find where to get a token for it.
type resourceMetadata struct {
	Resource               string   `json:"resource"`
	AuthorizationServers   []string `json:"authorization_servers"`
	BearerMethodsSupported []string `json:"bearer_methods_supported"`
}

// serveMetadata answers a request for the resource's metadata, and reports
// whether r was one.
func (a *Authenticator) serveMetadata(w http.ResponseWriter, r *http.Request) bool {
	if a.metadataPath == "" || r.URL.Path != a.metadataPath {
		return false
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		httpjson.Error(w, r, http.StatusMethodNotAllowed, problem.CodeMethodNotAllowed, "")
		return true
	}
	w.Header().Set("Cache-Control", "public, max-age=3600")
	httpjson.Write(w, r, http.StatusOK, resourceMetadata{
		Resource:               a.cfg.Resource,
		AuthorizationServers:   []string{a.cfg.Issuer},
		BearerMethodsSupported: []string{"header"},
	})
	return true
}

type metadataKey struct{}

// challenge returns a WWW-Authenticate value: Bearer, with params and,
// when the service names its resource, where its metadata is.
func challenge(ctx context.Context, params ...string) string {
	if u, ok := ctx.Value(metadataKey{}).(string); ok {
		params = append(params, `resource_metadata="`+u+`"`)
	}
	if len(params) == 0 {
		return "Bearer"
	}
	return "Bearer " + strings.Join(params, ", ")
}
