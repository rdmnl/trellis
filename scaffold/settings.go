package main

import (
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// A module's settings are the fields of the Settings struct its app declares
// (settings.go). Each is read from the environment variable
// <MODULE>_<FIELD>, in upper snake case, or the one its env:"…" tag names
// (a variable other systems set), when the service starts; it is required
// unless it has a default:"…" tag. A variable is read by one setting,
// unless every setting reading it says shared:"true" (and they agree on
// its type and default); a shared setting may also read one of the
// platform's variables a token issuer must agree with (sharedPlatform).
// The generated code reads them in the root, and the app reads them as
// s.ports.Settings.

// settingInfo is one field of a module's Settings.
type settingInfo struct {
	Name       string // the field
	Type       string // its Go type
	Var        string // its environment variable
	Parser     string // the platform/env function parsing it
	Default    string // its default:"…", when HasDefault
	HasDefault bool
	Shared     bool     // shared:"true": other settings may read its variable
	Secret     bool     // secret:"true", or a name that says so: its value is never logged
	OneOf      []string // oneof:"…": the values it takes; nil for any
	Doc        string   // its doc comment, on one line
	Module     string
}

// Kind says how the setting is read: its type, and required or its default.
func (s settingInfo) Kind() string {
	k := s.Type + ", required"
	if s.HasDefault {
		k = fmt.Sprintf("%s, default %q", s.Type, s.Default)
	}
	if len(s.OneOf) > 0 {
		k += ", one of " + strings.Join(s.OneOf, " ")
	}
	if s.Shared {
		k += ", shared"
	}
	if s.Secret {
		k += ", secret"
	}
	return k
}

// sameRead reports whether s and o read their variable alike: the same
// type and values, both required or both with the same default, and both
// secret or neither.
func (s settingInfo) sameRead(o settingInfo) bool {
	return s.Type == o.Type && s.HasDefault == o.HasDefault && s.Default == o.Default &&
		s.Secret == o.Secret && slices.Equal(s.OneOf, o.OneOf)
}

// sharedPlatform are the platform's variables a shared setting may read,
// with the capability that reads them and where the composition root's
// Config holds their value: what a module issuing the service's tokens
// must write as the platform checks it. Every other platform variable
// (a database URL, a key) is the platform's alone.
var sharedPlatform = map[string]struct{ needs, field string }{
	"AUTH_ISSUER":       {"auth", "Auth.Issuer"},
	"AUTH_AUDIENCE":     {"auth", "Auth.Audience"},
	"AUTH_RESOURCE":     {"auth", "Auth.Resource"},
	"AUTH_COOKIE":       {"auth", "Auth.Cookie"},
	"AUTH_SCOPE_CLAIM":  {"auth", "Auth.ScopeClaim"},
	"AUTH_TOKEN_TYPE":   {"auth", "Auth.TokenType"},
	"AUTH_TENANT_CLAIM": {"tenancy", "Auth.TenantClaim"},
}

// settingsInfo is what a module's Settings declares. A nil *settingsInfo
// means the module declares no Settings.
type settingsInfo struct {
	Fields   []settingInfo
	Validate bool // Settings has a Validate() error method
	file     string
	closing  token.Pos // the closing brace of the struct
	fset     *token.FileSet
}

// settingTypes are the Go types a setting can have, with the platform/env
// function that parses each and a check of a default.
var settingTypes = map[string]struct {
	parser string
	check  func(string) error
}{
	"string":        {"String", func(string) error { return nil }},
	"bool":          {"Bool", func(s string) error { _, err := strconv.ParseBool(s); return err }},
	"int":           {"Int", func(s string) error { _, err := strconv.Atoi(s); return err }},
	"int64":         {"Int64", func(s string) error { _, err := strconv.ParseInt(s, 10, 64); return err }},
	"float64":       {"Float64", func(s string) error { _, err := strconv.ParseFloat(s, 64); return err }},
	"time.Duration": {"Duration", func(s string) error { _, err := time.ParseDuration(s); return err }},
	"[]string":      {"Strings", func(string) error { return nil }},
}

func settingTypeList() string {
	return "string, bool, int, int64, float64, time.Duration or []string (comma-separated)"
}

// platformVars are the variables the service reads besides the modules'
// settings, as scaffold env lists them.
func platformVars(pg, auth, objStore, errReports bool, tenant string, tickets bool) []settingInfo {
	vars := []settingInfo{
		{Var: "HTTP_ADDR", Type: "string", Default: ":8080", HasDefault: true, Doc: "The address the HTTP server listens on."},
		{Var: "LOG_FORMAT", Type: "string", Default: "json", HasDefault: true, Doc: "How log records are written: json (one object per line, for a log collector) or text (key=value, for a terminal)."},
		{Var: "LOG_LEVEL", Type: "string", Default: "info", HasDefault: true, Doc: "The least severe records written: debug, info, warn or error. Sentry gets every error whatever it is."},
		{Var: "PROCESS", Type: "string", Default: "all", HasDefault: true, Doc: "What this process runs: all, api (the modules' routes) or worker (their background work, and GET /healthz)."},
		{Var: "OTEL_EXPORTER_OTLP_ENDPOINT", Type: "string", Default: "", HasDefault: true, Doc: "The OTLP/HTTP collector to export traces and metrics to; unset, nothing is exported."},
		{Var: "OTEL_SDK_DISABLED", Type: "bool", Default: "false", HasDefault: true, Doc: "true turns exporting off, even with an endpoint."},
		{Var: "OTEL_SERVICE_NAME", Type: "string", HasDefault: true, Doc: "The service's name in traces and metrics; by default, the binary's name."},
		{Var: "TELEMETRY_IN_REGION", Type: "bool", Default: "false", HasDefault: true, Doc: "true says the OTLP collector is in the region the service's data stays in: traces, logs and metrics then carry their texts, scrubbed of credentials, emails and URLs' paths and queries. Otherwise they carry only what is known to be safe."},
		{Var: "HTTP_TRUSTED_PROXIES", Type: "[]string", Default: "", HasDefault: true, Doc: "The proxies in front of the service (load balancers), comma-separated, each an address or a network (10.0.0.0/8): httpjson.ClientAddr believes the X-Forwarded-For they send. Unset, a client's address is its connection's."},
		{Var: "HTTP_READ_TIMEOUT", Type: "time.Duration", Default: "30s", HasDefault: true, Doc: "How long a client has to send its whole request. A body a route reads with httpjson.BodyReader may take longer, as long as it keeps coming, for an hour at most. 0: no limit."},
		{Var: "HTTP_WRITE_TIMEOUT", Type: "time.Duration", Default: "2m", HasDefault: true, Doc: "How long a request may take from its arrival to the end of its answer, which is cut off then. After a body a route reads with httpjson.BodyReader, it counts from the body's end. Event streams (sse.Serve) set their own. 0: no limit."},
		{Var: "HTTP_IDLE_TIMEOUT", Type: "time.Duration", Default: "2m", HasDefault: true, Doc: "How long a connection is kept open between two requests: longer than the load balancer in front keeps it. 0: HTTP_READ_TIMEOUT's."},
		{Var: "HTTP_TRUSTED_TRACES", Type: "[]string", Default: "", HasDefault: true, Doc: "The networks, comma-separated, of the deployment's own services that call this one: their requests continue the trace they name (traceparent). Any other request begins a trace of its own, linked to the one it names. Unset, every request does."},
		{Var: "SHUTDOWN_DELAY", Type: "time.Duration", Default: "0s", HasDefault: true, Doc: "How long the service goes on serving once told to stop, with GET /readyz failing, so that a load balancer sends requests elsewhere first: 5s behind one that looks every few seconds."},
		{Var: "SHUTDOWN_TIMEOUT", Type: "time.Duration", Default: "10s", HasDefault: true, Doc: "How long running requests and jobs get to finish as the service stops; then they are cut short."},
		{Var: "PROBLEM_TYPES_URL", Type: "string", Default: "", HasDefault: true, Doc: "Where the service documents its problem types, ending in / or #: a problem's type is it followed by the code (https://docs.example.com/problems/order_not_found). Unset, every problem's type is about:blank."},
		{Var: "STANDINS", Type: "[]string", Default: "", HasDefault: true, Doc: "Gateways to replace by their stand-ins, as <module>/<gateway>, comma-separated: for a command, or serving routes locally (then GET /readyz fails); never in a worker process."},
	}
	if pg {
		vars = append(vars,
			settingInfo{Var: "DATABASE_URL", Type: "string", Secret: true, Doc: "The database's postgres:// URL, as the service's login: no rights of its own; it acts as the module roles cmd/migrate grants it. The service refuses a login with more."},
			settingInfo{Var: "DATABASE_STATEMENT_TIMEOUT", Type: "time.Duration", Default: "30s", HasDefault: true, Doc: "How long a request's statement may run before PostgreSQL ends it. 0: no limit."},
			settingInfo{Var: "DATABASE_BACKGROUND_STATEMENT_TIMEOUT", Type: "time.Duration", Default: "5m", HasDefault: true, Doc: "The same for a statement of background work (jobs, event handlers, relays). 0: no limit."},
			settingInfo{Var: "DATABASE_IDLE_TRANSACTION_TIMEOUT", Type: "time.Duration", Default: "1m", HasDefault: true, Doc: "How long a transaction may wait for its next statement before PostgreSQL ends it, and its connection. 0: no limit."},
			settingInfo{Var: "JOB_POLL_INTERVAL", Type: "time.Duration", Default: "1s", HasDefault: true, Doc: "How often each module's River looks for jobs it was not told of: queued by another process (PROCESS=api for PROCESS=worker), or inside a transaction. Each worker sends about (modules with jobs or an inbox) / interval fetch queries a second when idle, besides each relay's look every 2s at most."},
			settingInfo{Var: "MIGRATE_DATABASE_URL", Type: "string", Secret: true, Doc: "Read by cmd/migrate only: the database's postgres:// URL, as a login with CREATEROLE that may create schemas in it (its owner), or a superuser. It creates the module roles and grants them to DATABASE_URL's login."})
	}
	if auth {
		vars = append(vars, authVars()...)
	}
	if objStore {
		vars = append(vars, settingInfo{Var: "STORAGE_URL", Type: "string", Secret: true, Doc: "The object store: s3://[key:secret@]host[:port]/bucket[/prefix][?region=…&public=…] (s3+http:// for plain http). Without key:secret, the provider's default credentials (IAM role, workload identity)."})
	}
	if errReports {
		vars = append(vars, sentryVars...)
	}
	if tenant != "" {
		vars = append(vars, tenancyVars(tenant)...)
	}
	if tickets {
		vars = append(vars, ticketKeysVar)
	}
	return vars
}

// ticketKeysVar is read when a module seals tickets (scaffold tickets).
var ticketKeysVar = settingInfo{Var: "TICKET_KEYS", Type: "string", Secret: true,
	Doc: "The keys sealing the modules' tickets, comma-separated, each 32 random bytes in base64 (openssl rand -base64 32): the first seals, every one opens. Rotate by putting a new key first; drop an old one only once no ticket it sealed must open (a lasting ticket never expires)."}

// sentryVars are the variables of the sentry capability.
var sentryVars = []settingInfo{
	{Var: "SENTRY_DSN", Type: "string", Secret: true, Default: "", HasDefault: true, Doc: "The Sentry project's DSN: every record logged at ERROR is reported to it, with its error's types, its safe attributes and its trace. Unset, nothing is reported."},
	{Var: "SENTRY_ENVIRONMENT", Type: "string", Default: "", HasDefault: true, Doc: "Where the service runs, as Sentry shows it: production, staging."},
	{Var: "SENTRY_RELEASE", Type: "string", Default: "", HasDefault: true, Doc: "The build, as Sentry shows it; by default, the binary's version (-version)."},
	{Var: "SENTRY_IN_REGION", Type: "bool", Default: "false", HasDefault: true, Doc: "true says the Sentry server is in the region the service's data stays in: events then carry their texts, scrubbed of credentials, emails and URLs' paths and queries. Otherwise they carry only what is known to be safe."},
}

// reservedVar reports whether name is a variable the platform reads, or
// may read.
func reservedVar(name string) bool {
	switch {
	case name == "HTTP_ADDR", name == "HTTP_TRUSTED_PROXIES", name == "HTTP_READ_TIMEOUT", name == "HTTP_WRITE_TIMEOUT", name == "HTTP_IDLE_TIMEOUT", name == "HTTP_TRUSTED_TRACES", name == "SHUTDOWN_DELAY", name == "SHUTDOWN_TIMEOUT",
		name == "DATABASE_STATEMENT_TIMEOUT", name == "DATABASE_BACKGROUND_STATEMENT_TIMEOUT", name == "DATABASE_IDLE_TRANSACTION_TIMEOUT", name == "PROCESS", name == "STANDINS", name == "LOG_FORMAT", name == "LOG_LEVEL", name == "PROBLEM_TYPES_URL", name == "TELEMETRY_IN_REGION", name == "DATABASE_URL", name == "MIGRATE_DATABASE_URL", name == "TEST_DATABASE_URL",
		name == "JOB_POLL_INTERVAL", name == "POSTGRESTEST_SKIP", name == "STORAGE_URL", name == "TEST_STORAGE_URL", name == "STORAGETEST_SKIP", name == "TICKET_KEYS":
		return true
	case strings.HasPrefix(name, "OTEL_"), strings.HasPrefix(name, "SENTRY_"):
		return true
	}
	for _, v := range append(authVars(), tenancyVars("tenant")...) {
		if name == v.Var {
			return true
		}
	}
	return false
}

// envVarOf is the environment variable of field f of module m's Settings:
// SMTPHost of notifications is NOTIFICATIONS_SMTP_HOST.
func envVarOf(m, f string) string {
	return strings.ToUpper(m) + "_" + upperSnake(f)
}

// upperSnake turns a Go name into upper snake case, keeping initialisms
// whole: SMTPHost is SMTP_HOST, MaxItems2 is MAX_ITEMS2.
func upperSnake(s string) string {
	r := []rune(s)
	var b strings.Builder
	for i, c := range r {
		if i > 0 && unicode.IsUpper(c) {
			prev := r[i-1]
			nextLower := i+1 < len(r) && unicode.IsLower(r[i+1])
			if unicode.IsLower(prev) || unicode.IsDigit(prev) || (unicode.IsUpper(prev) && nextLower) {
				b.WriteByte('_')
			}
		}
		b.WriteRune(unicode.ToUpper(c))
	}
	return b.String()
}

// secretName is the name of a variable that holds a secret, whether or not
// its setting says so; publicKeyName is one that looks it and is not.
var (
	secretName = regexp.MustCompile(`(^|_)(SECRETS?|PASSWORDS?|PASSPHRASES?|CREDENTIALS?)(_|$)|` +
		`(^|_)(KEYS?|TOKENS?|DSN|PEPPER)(_(PREVIOUS|OLD|NEXT|NEW|PEM|HEX|BASE64|[0-9]+))*$`)
	publicKeyName = regexp.MustCompile(`(^|_)PUBLIC_KEYS?(_|$)`)
)

// looksSecret reports whether variable name's name says it holds a secret.
func looksSecret(name string) bool {
	return secretName.MatchString(name) && !publicKeyName.MatchString(name)
}

// settingTag is a setting's tag: default:"…", env:"…", shared:"true",
// secret:"…" and oneof:"…", each at most once.
var settingTag = regexp.MustCompile(`^[a-z]+:"(?:[^"\\]|\\.)*"(?: [a-z]+:"(?:[^"\\]|\\.)*")*$`)

// settingTagKey is one key of a setting's tag.
var settingTagKey = regexp.MustCompile(`(?:^| )([a-z]+):"`)

// envName is an environment variable a setting may name: upper snake case.
var envName = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// settingsOf reads the Settings struct module m's app declares in dir, and
// checks it: one exported field per line, of a supported type, with a
// default that parses, and a variable no other setting or the platform
// uses.
func settingsOf(dir, m string) (*settingsInfo, error) {
	info, err := parseSettings(dir, moduleOwner(m))
	return info, seeDocs("config", err)
}

// settingsOwner is what declares a Settings struct: a module's app, one of
// its gateways, a gateway's stand-in, or its worker.
type settingsOwner struct {
	module string // the module
	name   string // how errors and scaffold env name it: orders, orders/mailer, orders/mailer/standin
	prefix string // its variables' prefix: ORDERS, ORDERS_MAILER, ORDERS_MAILER_STANDIN
}

func moduleOwner(m string) settingsOwner {
	return settingsOwner{module: m, name: m, prefix: strings.ToUpper(m)}
}

// workerOwner is module m's worker.
func workerOwner(m string) settingsOwner {
	return settingsOwner{module: m, name: m + "/worker", prefix: strings.ToUpper(m) + "_WORKER"}
}

// gatewayOwner is gateway g of module m, or its stand-in.
func gatewayOwner(m, g string, standin bool) settingsOwner {
	o := settingsOwner{module: m, name: m + "/" + g, prefix: strings.ToUpper(m) + "_" + upperSnake(g)}
	if standin {
		o.name += "/standin"
		o.prefix += "_STANDIN"
	}
	return o
}

// gatewaySettingsOf reads the Settings a gateway's (or stand-in's) own
// package declares in dir, as settingsOf does a module's.
func gatewaySettingsOf(dir, m, g string, standin bool) (*settingsInfo, error) {
	info, err := parseSettings(dir, gatewayOwner(m, g, standin))
	return info, seeDocs("gateways", err)
}

// parseSettings is settingsOf, its errors not yet naming the guide.
func parseSettings(dir string, owner settingsOwner) (*settingsInfo, error) {
	files, err := filesIn(dir, "*.go")
	if err != nil {
		return nil, err
	}
	var info *settingsInfo
	var validate *ast.FuncDecl
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") || strings.HasSuffix(name, "_gen.go") {
			continue
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, name, nil, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					ts, ok := spec.(*ast.TypeSpec)
					if !ok || ts.Name.Name != "Settings" {
						continue
					}
					st, ok := ts.Type.(*ast.StructType)
					if !ok || ts.TypeParams != nil || ts.Assign.IsValid() {
						return nil, fmt.Errorf("%s: Settings is a struct of the module's settings", rel(dir, name))
					}
					if info, err = settingFields(st, owner, rel(dir, name)); err != nil {
						return nil, err
					}
					info.file, info.closing, info.fset = name, st.Fields.Closing, fset
				}
			case *ast.FuncDecl:
				if d.Recv != nil && d.Name.Name == "Validate" && receiverIs(d.Recv, "Settings") {
					validate = d
				}
			}
		}
	}
	if info == nil {
		if validate != nil {
			return nil, fmt.Errorf("%s: a Validate method without a Settings struct", owner.name)
		}
		return nil, nil
	}
	if validate != nil {
		t := validate.Type
		if len(t.Params.List) != 0 || t.Results == nil || len(t.Results.List) != 1 || types.ExprString(t.Results.List[0].Type) != "error" {
			return nil, fmt.Errorf("%s: Settings.Validate has the signature Validate() error", owner.name)
		}
		info.Validate = true
	}
	return info, nil
}

// checkSharedRead checks setting s against the first setting of another
// struct reading its variable (first), and the platform's (platform): a
// variable read twice is shared by every reader, alike.
func checkSharedRead(s settingInfo, first, platform map[string]settingInfo) error {
	if p, ok := sharedPlatform[s.Var]; ok {
		pv, read := platform[s.Var]
		switch {
		case !read:
			return fmt.Errorf("setting %s.%s reads the platform's %s, which only the %s capability reads: enable %s", s.Module, s.Name, s.Var, p.needs, p.needs)
		case !s.sameRead(pv):
			return fmt.Errorf("setting %s.%s reads the platform's %s as %s; the platform reads it as %s: declare it the same",
				s.Module, s.Name, s.Var, s.Kind(), pv.Kind())
		}
	}
	other, ok := first[s.Var]
	switch {
	case !ok:
		return nil
	case !s.Shared || !other.Shared:
		return fmt.Errorf("settings %s.%s and %s.%s are both read from %s: have one name another variable (env:\"…\"), or say shared:\"true\" on both, for one value the deployment gives every reader",
			other.Module, other.Name, s.Module, s.Name, s.Var)
	case !s.sameRead(other):
		return fmt.Errorf("settings %s.%s (%s) and %s.%s (%s) share %s: declare them the same type and values (oneof), both required or with the same default, and both secret or neither",
			other.Module, other.Name, other.Kind(), s.Module, s.Name, s.Kind(), s.Var)
	}
	return nil
}

// knownTagKeys reports whether tag's keys are settings' (settingTag), each
// at most once.
func knownTagKeys(tag string) bool {
	seen := map[string]bool{}
	for _, m := range settingTagKey.FindAllStringSubmatch(tag, -1) {
		k := m[1]
		if !slices.Contains([]string{"default", "env", "shared", "secret", "oneof"}, k) || seen[k] {
			return false
		}
		seen[k] = true
	}
	return true
}

func settingFields(st *ast.StructType, owner settingsOwner, file string) (*settingsInfo, error) {
	info := &settingsInfo{}
	seen := map[string]string{}
	for _, f := range st.Fields.List {
		if len(f.Names) != 1 {
			return nil, fmt.Errorf("%s: Settings: declare one named field per line", file)
		}
		name := f.Names[0].Name
		if !ast.IsExported(name) {
			return nil, fmt.Errorf("%s: Settings.%s: a setting is an exported field", file, name)
		}
		if name == "Validate" {
			return nil, fmt.Errorf("%s: Settings.Validate: the name of Settings' check; name the setting after what it sets", file)
		}
		typ := types.ExprString(f.Type)
		t, ok := settingTypes[typ]
		if !ok {
			return nil, fmt.Errorf("%s: Settings.%s: type %s; a setting is a %s", file, name, typ, settingTypeList())
		}
		s := settingInfo{Name: name, Type: typ, Parser: t.parser, Var: owner.prefix + "_" + upperSnake(name), Module: owner.name}
		secretSaid := false
		if f.Tag != nil {
			tag, err := strconv.Unquote(f.Tag.Value)
			if err != nil || !settingTag.MatchString(tag) || !knownTagKeys(tag) {
				return nil, fmt.Errorf("%s: Settings.%s: a setting takes the tags default:\"…\", env:\"…\", shared:\"true\", secret:\"true\" and oneof:\"…\", each at most once", file, name)
			}
			if v, ok := reflect.StructTag(tag).Lookup("shared"); ok {
				if v != "true" {
					return nil, fmt.Errorf("%s: Settings.%s: shared:%q: a shared setting says shared:\"true\"", file, name, v)
				}
				s.Shared = true
			}
			if v, ok := reflect.StructTag(tag).Lookup("env"); ok {
				if !envName.MatchString(v) {
					return nil, fmt.Errorf("%s: Settings.%s: env:%q: name an environment variable in upper snake case (POD_IP)", file, name, v)
				}
				s.Var = v
			}
			if v, ok := reflect.StructTag(tag).Lookup("oneof"); ok {
				if s.OneOf = strings.Split(v, ","); typ != "string" && typ != "[]string" {
					return nil, fmt.Errorf("%s: Settings.%s: oneof on a %s: only a string or a []string lists the values it takes; check another in Validate", file, name, typ)
				}
				for i, item := range s.OneOf {
					if item == "" || item != strings.TrimSpace(item) || slices.Contains(s.OneOf[:i], item) {
						return nil, fmt.Errorf("%s: Settings.%s: oneof:%q: list each value once, separated by commas alone (oneof:\"fast,slow\")", file, name, v)
					}
				}
			}
			if v, ok := reflect.StructTag(tag).Lookup("secret"); ok {
				if v != "true" && v != "false" {
					return nil, fmt.Errorf("%s: Settings.%s: secret:%q: a setting says secret:\"true\", or \"false\" when only its name looks like a secret's", file, name, v)
				}
				secretSaid, s.Secret = true, v == "true"
			}
			s.Default, s.HasDefault = reflect.StructTag(tag).Lookup("default")
			if s.HasDefault {
				if err := t.check(s.Default); err != nil && s.Default != "" {
					return nil, fmt.Errorf("%s: Settings.%s: default %q is not a %s", file, name, s.Default, typ)
				} else if err != nil && typ != "string" && typ != "[]string" {
					return nil, fmt.Errorf("%s: Settings.%s: an empty default is a %s's zero value only for string and []string; give one (default:%q)",
						file, name, typ, zeroText(typ))
				}
				if bad := s.notOneOf(s.Default); bad != "" {
					return nil, fmt.Errorf("%s: Settings.%s: default %q is not one of %s", file, name, bad, strings.Join(s.OneOf, ", "))
				}
			}
		}
		if len(s.OneOf) > 0 {
			s.Parser = map[string]string{"string": "OneOf", "[]string": "EachOneOf"}[typ] + "(" + quotedList(s.OneOf) + ")"
		}
		if !secretSaid {
			s.Secret = (typ == "string" || typ == "[]string") && looksSecret(s.Var)
		}
		if _, ok := sharedPlatform[s.Var]; reservedVar(s.Var) && (!ok || !s.Shared) {
			if ok {
				return nil, fmt.Errorf("%s: Settings.%s: its variable %s is the platform's; to read the platform's value, say shared:\"true\"", file, name, s.Var)
			}
			return nil, fmt.Errorf("%s: Settings.%s: its variable %s is the platform's; rename the setting or the variable it names", file, name, s.Var)
		}
		if other, ok := seen[s.Var]; ok {
			return nil, fmt.Errorf("%s: Settings.%s and Settings.%s are both read from %s; rename one", file, other, name, s.Var)
		}
		seen[s.Var] = name
		if f.Doc != nil {
			s.Doc = strings.Join(strings.Fields(f.Doc.Text()), " ")
		}
		info.Fields = append(info.Fields, s)
	}
	return info, nil
}

// notOneOf is the first value of v, a default, that s does not take, or "".
func (s settingInfo) notOneOf(v string) string {
	if len(s.OneOf) == 0 {
		return ""
	}
	values := []string{v}
	if s.Type == "[]string" {
		values = strings.Split(v, ",")
	}
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" && !slices.Contains(s.OneOf, v) {
			return v
		}
	}
	return ""
}

func quotedList(values []string) string {
	quoted := make([]string, len(values))
	for i, v := range values {
		quoted[i] = strconv.Quote(v)
	}
	return strings.Join(quoted, ", ")
}

func zeroText(typ string) string {
	switch typ {
	case "bool":
		return "false"
	case "time.Duration":
		return "0s"
	}
	return "0"
}

func rel(dir, name string) string {
	return filepath.Join(filepath.Base(filepath.Dir(dir)), filepath.Base(dir), filepath.Base(name))
}

// addSetting declares setting name of type typ in module m's Settings, with
// def as its default when hasDefault.
func (p *project) addSetting(m, name, typ, def string, hasDefault bool) error {
	if !p.isModule(m) {
		return fmt.Errorf("no module %s", m)
	}
	if !ast.IsExported(name) || !token.IsIdentifier(name) {
		return fmt.Errorf("setting name %q: use an exported Go name saying what it sets (SMTPHost, MaxItems)", name)
	}
	t, ok := settingTypes[typ]
	if !ok {
		return fmt.Errorf("setting type %q: a setting is a %s", typ, settingTypeList())
	}
	if hasDefault {
		if strings.Contains(def, "`") {
			return fmt.Errorf("default %q: a default has no backquote", def)
		}
		emptyText := def == "" && (typ == "string" || typ == "[]string")
		if err := t.check(def); err != nil && !emptyText {
			return fmt.Errorf("default %q is not a %s", def, typ)
		}
	}
	if name == "Validate" {
		return fmt.Errorf("setting name Validate: the name of Settings' check; name the setting after what it sets")
	}
	v := envVarOf(m, name)
	if reservedVar(v) {
		return fmt.Errorf("setting %s of module %s would be read from %s, which is the platform's; rename the setting", name, m, v)
	}
	appDir := p.moduleFile(m, "internal", "app")
	info, err := settingsOf(appDir, m)
	if err != nil {
		return err
	}
	if info != nil {
		for _, s := range info.Fields {
			switch {
			case s.Name == name:
				return fmt.Errorf("module %s already has a setting %s", m, name)
			case s.Var == v:
				return fmt.Errorf("settings %s and %s of module %s would both be read from %s; rename one", s.Name, name, m, v)
			}
		}
	}
	if info == nil {
		if err := p.create(filepath.Join(appDir, "settings.go"), "settings", tmplSettingsFile, data{M: m}); err != nil {
			return err
		}
		if info, err = settingsOf(appDir, m); err != nil {
			return err
		}
	}
	field := "\t// " + name + ": say what it sets"
	if typ == "time.Duration" {
		field += ", such as how long it waits"
	}
	field += ".\n\t" + name + " " + typ
	if hasDefault {
		field += " `default:" + strconv.Quote(def) + "`"
	}
	field += "\n"
	src, err := os.ReadFile(info.file)
	if err != nil {
		return err
	}
	at := info.fset.Position(info.closing).Offset
	if len(info.Fields) > 0 {
		field = "\n" + field // a blank line between documented fields
	}
	out := append(append(append([]byte(nil), src[:at]...), field...), src[at:]...)
	if err := p.writeFile(info.file, out); err != nil {
		return err
	}
	if typ == "time.Duration" {
		err = p.ensureImport(info.file, "time")
	} else {
		err = p.formatFile(info.file)
	}
	if err != nil {
		return err
	}
	p.note("updated", info.file)
	return p.sync()
}

// ensureTestEnv creates module m's test-support package, <m>test, with its
// Env, unless it exists: the module's settings for tests of the whole
// service, which the root's ConfigForTest reads. It is the developer's file:
// sync never changes it once written.
func (p *project) ensureTestEnv(m string, fields []settingInfo) error {
	name := p.moduleFile(m, m+"test", "env.go")
	if exists(name) {
		return nil
	}
	// The platform's variables a shared setting reads are the platform's
	// values in ConfigForTest: the module's Env gives none.
	fields = slices.DeleteFunc(slices.Clone(fields), func(s settingInfo) bool {
		_, ok := sharedPlatform[s.Var]
		return ok
	})
	return p.create(name, "testenv", tmplTestEnv, data{M: m, Settings: fields})
}

const tmplTestEnv = `// Package {{.M}}test helps tests run the whole service with the {{.M}}
// module: the tests of internal/root build every module, with the settings
// each module's Env gives (go tool scaffold docs config).
package {{.M}}test

import "testing"

// Env returns the {{.M}} module's settings for tests of the whole service, as
// the environment variables the service reads them from (scaffold env lists
// them). A variable left out takes its default; a required one left out, or
// empty, fails those tests. When a gateway or the worker connects to an
// outside service as the service starts, start a fake of it here
// (httptest.NewServer, closed with t.Cleanup) and return its address.
func Env(t testing.TB) map[string]string {
	t.Helper()
	return map[string]string{
{{- range .Settings}}{{if not .HasDefault}}
		"{{.Var}}": "", // required: {{.Type}}
{{- end}}{{end}}
	}
}
`

// owned are the Settings the module declares: its app's, its worker's, its
// HTTP API's, its periodic jobs', its gateways' and their stand-ins'.
func (info *moduleInfo) owned() []*settingsInfo {
	all := []*settingsInfo{info.settings, info.workerNew.Own, info.httpNew.Own, info.jobSettings}
	for _, g := range info.gateways {
		all = append(all, g.Own)
		if g.Standin != nil {
			all = append(all, g.Standin.Own)
		}
	}
	return slices.DeleteFunc(all, func(o *settingsInfo) bool { return o == nil })
}

// printEnv writes every environment variable the service reads, as an
// env file: the required ones to fill in, the optional ones commented out,
// at their defaults.
func (p *project) printEnv() error {
	text, err := p.envFile()
	if err != nil {
		return err
	}
	fmt.Print(text)
	return nil
}

// envFile is what printEnv writes.
func (p *project) envFile() (string, error) {
	mods, err := p.modules()
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("# The environment variables the service reads (scaffold env).\n")
	b.WriteString("# Fill in the required ones; uncomment an optional one to change it.\n")
	// Each variable once, in the order its first reader comes, with every
	// setting reading it.
	var vars []string
	readers := map[string][]settingInfo{}
	write := func(s settingInfo) {
		if _, ok := readers[s.Var]; !ok {
			vars = append(vars, s.Var)
		}
		readers[s.Var] = append(readers[s.Var], s)
	}
	flush := func(rs []settingInfo) {
		s := rs[0]
		b.WriteString("\n")
		for _, r := range rs {
			if r.Doc != "" {
				b.WriteString("# " + r.Doc + "\n")
				break
			}
		}
		for _, r := range rs {
			if r.Module != "" {
				fmt.Fprintf(&b, "# %s: Settings.%s, %s.\n", r.Module, r.Name, r.Kind())
			} else if r.Secret {
				b.WriteString("# The platform's, secret.\n")
			}
		}
		if s.HasDefault {
			fmt.Fprintf(&b, "# %s=%s\n", s.Var, shellValue(s.Default))
		} else {
			fmt.Fprintf(&b, "%s=\n", s.Var)
		}
	}
	tenant, err := p.tenancyName()
	if err != nil {
		return "", err
	}
	tickets := false
	for _, m := range mods {
		tickets = tickets || exists(p.moduleFile(m, "internal", "app", "tickets.go"))
	}
	for _, s := range platformVars(p.postgres(), p.auth(), p.storage(), p.sentry(), tenant, tickets) {
		write(s)
	}
	for _, m := range mods {
		info, err := p.inspect(m, mods)
		if err != nil {
			return "", err
		}
		for _, o := range info.owned() {
			for _, s := range o.Fields {
				write(s)
			}
		}
	}
	for _, v := range vars {
		flush(readers[v])
	}
	return b.String(), nil
}

// shellPlain is a value a shell reads as it is written.
var shellPlain = regexp.MustCompile(`^[A-Za-z0-9_./:@%+,=-]*$`)

// shellValue writes v so that a shell loading the env file (source .env)
// reads it whole: in single quotes when it holds anything the shell gives a
// meaning, which direnv and dotenv files read alike.
func shellValue(v string) string {
	if shellPlain.MatchString(v) {
		return v
	}
	return "'" + strings.ReplaceAll(v, "'", `'\''`) + "'"
}

// formatFile gofmts a Go file in place.
func (p *project) formatFile(name string) error {
	src, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	out, err := format.Source(src)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return p.writeFile(name, out)
}
