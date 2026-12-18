package env

import (
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// Setting is a variable a Reader has read, as it may be logged.
type Setting struct {
	Name string
	// Value is the variable's value, or its default. A secret's is
	// SecretValue, or empty when it has none; a URL's is without its user,
	// password and query.
	Value string
	// Default is whether the variable is unset, and Value its default.
	Default bool
}

// SecretValue stands for the value of a secret that has one.
const SecretValue = "[secret]"

// maxShown is how much of a value is shown, in characters.
const maxShown = 200

// Settings returns every variable r, and the Readers nested in it, have
// read, by name, for the service to log what it runs with.
func (r *Reader) Settings() []Setting {
	out := make([]Setting, 0, len(r.seen.values))
	for _, s := range r.seen.values {
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b Setting) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// Merge returns the settings of every list, by name, each once.
func Merge(lists ...[]Setting) []Setting {
	all := slices.Concat(lists...)
	slices.SortStableFunc(all, func(a, b Setting) int { return strings.Compare(a.Name, b.Name) })
	return slices.CompactFunc(all, func(a, b Setting) bool { return a.Name == b.Name })
}

// saw records what variable name was read as. The value itself is not kept.
func (r *Reader) saw(name, v string, unset bool) {
	if r.seen.secret[name] && v != "" {
		v = SecretValue
	}
	r.seen.values[name] = Setting{Name: name, Value: shown(v), Default: unset}
}

// shown is v as it may be logged: what looks like a credential is left out,
// whether or not the variable was said to be secret.
func shown(v string) string {
	if strings.Contains(v, "://") {
		v = shownURL(v)
	} else if regexp.MustCompile(`(?i)(password|passwd|secret|token)\s*=|private key|"d"\s*:|[^\s,/@]+:[^\s]*@`).MatchString(v) {
		return SecretValue
	}
	if r := []rune(v); len(r) > maxShown {
		return string(r[:maxShown]) + "…"
	}
	return v
}

// shownURL is the URL v without its user and password, query and fragment:
// any may hold a credential. One that does not parse, or has an @ where no
// user is (a password with a / in it, a list of URLs), is not shown.
func shownURL(v string) string {
	u, err := url.Parse(v)
	if err != nil || u.Host == "" || (u.User == nil && strings.Contains(v, "@")) || strings.Contains(u.Path, "@") {
		return SecretValue
	}
	out := u.Scheme + "://"
	if u.User != nil {
		out += "…@"
	}
	out += u.Host + u.EscapedPath()
	if u.RawQuery != "" {
		out += "?…"
	}
	if u.Fragment != "" {
		out += "#…"
	}
	return out
}
