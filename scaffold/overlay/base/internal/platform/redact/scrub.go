package redact

import (
	"net/url"
	"regexp"
	"strings"
)

// These find what Scrub takes out of a text.
var (
	urlPattern    = regexp.MustCompile("\\b[A-Za-z][A-Za-z0-9+.-]*://[^\\s\"'`<>]*")
	emailPattern  = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}`)
	bearerPattern = regexp.MustCompile(`\b([Bb]earer|BEARER|[Bb]asic|BASIC)(\s+)([A-Za-z0-9._~+/-]+=*)`)
	jwtPattern    = regexp.MustCompile(`\bey[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{2,}(?:\.[A-Za-z0-9_-]*)+`)
	// apiKeyPattern is the prefixes API keys announce themselves with.
	apiKeyPattern = regexp.MustCompile(`\b(?:(?:sk|pk|rk|whsec|gh[opsu]|github_pat|glpat|xox[a-z])[-_][A-Za-z0-9_-]{16,}|AKIA[0-9A-Z]{16}|AIza[A-Za-z0-9_-]{35})`)
	// assignedPattern is a credential named beside its value: password=x,
	// "api_key": "x".
	assignedPattern = regexp.MustCompile(`(?i)\b((?:[a-z0-9]+[_-])*(?:password|passwd|secret|api[_-]?key|token|signature)\\?["']?\s?[=:]\s?\\?["']?)([^\s"'&,;}\\]+)`)
	// queryPattern is a query with no URL around it: ?code=x&state=y.
	queryPattern = regexp.MustCompile("\\?[A-Za-z0-9_.~%\\[\\]-]+=[^\\s\"'`<>]*")
	// pathPattern is an absolute path standing alone in a text.
	pathPattern = regexp.MustCompile("(^|[\\s\"'`(=\\[:,>])/[A-Za-z0-9._~%{@+-][^\\s\"'`<>]*")
)

// redactedPath replaces a path.
const redactedPath = "/[redacted]"

// urlTrailer is what may close the text around a URL rather than be part of
// it: kept after the scrubbed URL.
const urlTrailer = `.,;:!?)]}\`

// Scrub returns s without what no text may carry out of the service, in the
// region or not:
//
//   - A URL (any scheme://, quoted or not) keeps its scheme and host, with
//     its port; its user info is dropped, and a path, query or fragment
//     becomes /[redacted]: "https://api.example.com/[redacted]".
//   - A path standing alone, a file's too, becomes /[redacted], and a query
//     ?[redacted]: a path may hold a token, which nothing tells from an ID.
//   - An email address becomes [email].
//   - A bearer token, a JWT, an API key with a known prefix and the value of
//     a credential named beside it (password=…) become [token].
func Scrub(s string) string {
	s = scrubKnown(s)
	s = pathPattern.ReplaceAllString(s, "${1}"+redactedPath)
	return queryPattern.ReplaceAllLiteralString(s, "?[redacted]")
}

// scrubKnown is Scrub leaving paths that stand alone: for a text that is
// written in the code, and names routes.
func scrubKnown(s string) string {
	s = urlPattern.ReplaceAllStringFunc(s, scrubURL)
	s = emailPattern.ReplaceAllLiteralString(s, "[email]")
	s = bearerPattern.ReplaceAllStringFunc(s, scrubBearer)
	s = jwtPattern.ReplaceAllLiteralString(s, "[token]")
	s = apiKeyPattern.ReplaceAllLiteralString(s, "[token]")
	return assignedPattern.ReplaceAllStringFunc(s, scrubAssigned)
}

// scrubURL keeps the scheme and host (and port) of the URL u.
func scrubURL(u string) string {
	trimmed := strings.TrimRight(u, urlTrailer)
	trailer := u[len(trimmed):]
	scheme, rest, _ := strings.Cut(trimmed, "://")
	host, path := rest, ""
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		host, path = rest[:i], rest[i:]
	}
	if i := strings.LastIndexByte(host, '@'); i >= 0 {
		host = host[i+1:]
	}
	if path != "" && path != "/" {
		path = redactedPath
	}
	return scheme + "://" + host + path + trailer
}

// scrubBearer replaces the token after Bearer; a plain word ("bearer token
// missing") is no token, and stays.
func scrubBearer(m string) string {
	sub := bearerPattern.FindStringSubmatch(m)
	if plainWord(sub[3]) {
		return m
	}
	return sub[1] + sub[2] + "[token]"
}

// scrubAssigned replaces the value of a credential. After "token: ", which
// prose writes too ("invalid token: expired"), a plain word stays.
func scrubAssigned(m string) string {
	sub := assignedPattern.FindStringSubmatch(m)
	prose := strings.HasPrefix(strings.ToLower(sub[1]), "token:") && plainWord(sub[2])
	if prose || strings.HasPrefix(sub[2], "[") {
		return m
	}
	return sub[1] + "[token]"
}

// wordForm is a word as prose writes it: bearer, Bearer, BEARER.
var wordForm = regexp.MustCompile(`^(?:[A-Za-z]?[a-z]{0,20}|[A-Z]{1,20})$`)

func plainWord(s string) bool { return wordForm.MatchString(s) }

// Credential reports whether key, a query parameter as sent (it may be
// escaped), names a credential: one whose value is never recorded.
func Credential(key string) bool {
	if k, err := url.QueryUnescape(key); err == nil {
		key = k
	}
	switch normalKey(key) {
	case "code", "key":
		return true
	}
	return secretKey(key)
}

// secretKey reports whether an attribute named key holds a credential.
func secretKey(key string) bool {
	switch normalKey(key) {
	case "token", "access_token", "refresh_token", "id_token", "api_key", "apikey", "client_secret",
		"secret", "password", "passwd", "signature", "authorization", "cookie", "set_cookie":
		return true
	}
	return false
}

func normalKey(key string) string { return strings.ReplaceAll(strings.ToLower(key), "-", "_") }
