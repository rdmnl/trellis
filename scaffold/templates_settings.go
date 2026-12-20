package main

const tmplSettingsFile = `package app

// Settings are the {{.M}} module's settings.
//
// The service reads each field from an environment variable named after the
// module and the field, in upper snake case (SMTPHost is {{upper .M}}_SMTP_HOST),
// or the one its env tag names, for a variable other systems set
// (` + "`" + `env:"POD_IP"` + "`" + `), when it starts, and does not start when
// one is missing or invalid. A field is required unless it has a default:
// ` + "`" + `default:"30s"` + "`" + `, or ` + "`" + `default:""` + "`" + ` for an optional string. A value
// the deployment has once, read by other settings too, says
// ` + "`" + `shared:"true"` + "`" + ` in each. A string that takes a few values lists them,
// ` + "`" + `oneof:"fast,slow"` + "`" + `. One that is a secret says ` + "`" + `secret:"true"` + "`" + `,
// unless its variable's name says so (…_KEY, …_SECRET, …_PASSWORD, …_TOKEN):
// the service logs the others as it starts. The tests of the whole service read them from
// {{.M}}test.Env. A setting is a
// string, bool, int, int64, float64, time.Duration or []string
// (comma-separated). scaffold setting adds one; scaffold env lists every
// variable; go tool scaffold docs config explains them, and the names
// reserved for the platform.
//
// The app reads them as s.ports.Settings.
type Settings struct {
}

// Validate checks the settings together, once each is read, such as a minimum
// below its maximum. An error stops the service from starting.
func (s Settings) Validate() error {
	return nil
}
`

const tmplAssemblySettingsGen = `package assembly

import (
{{- if .SettingsCheck}}
	"errors"
	"fmt"
{{- end}}
{{- if .HasSettings}}

	"{{.Imp}}/internal/modules/{{.M}}/internal/app"
{{- end}}
{{- range .Gateways}}
{{- if .Own}}
	{{.Name}}gateway "{{$.Imp}}/internal/modules/{{$.M}}/internal/adapter/gateway/{{.Name}}"
{{- end}}
{{- if and .Standin .Standin.Own}}
	{{.Name}}standin "{{$.Imp}}/internal/modules/{{$.M}}/internal/adapter/gateway/{{.Name}}/standin"
{{- end}}
{{- end}}
{{- if .WorkerNew.Own}}
	"{{.Imp}}/internal/modules/{{.M}}/internal/adapter/worker"
{{- end}}
{{- if .HTTPNew.Own}}
	"{{.Imp}}/internal/modules/{{.M}}/internal/adapter/httpapi"
{{- end}}
{{- if .EveryJobs}}
	"{{.Imp}}/internal/modules/{{.M}}/internal/adapter/jobs"
{{- end}}
	"{{.Imp}}/internal/platform/env"
)

// Settings are the {{.M}} module's settings, read by LoadSettings: its app's
// Settings, and those of the adapters it builds: its gateways{{if .Standins}} (each one's own, or its
// stand-in's){{end}}{{if .Worker}}, and its worker, in a process that runs it{{end}}{{if .HTTPNew.Own}}, and its HTTP API, in a process that serves routes{{end}}.
type Settings struct {
{{- if .HasSettings}}
	app app.Settings
{{- end}}
{{- if .Worker}}
	// worker reports whether this process runs the module's worker: then
	// the assembly builds it{{if .WorkerNew.Own}}, and its settings are read{{end}}.
	worker bool
{{- end}}
{{- if .WorkerNew.Own}}
	workerSettings worker.Settings
{{- end}}
{{- if .HTTPNew.Own}}
	// api reports whether this process serves routes: then the assembly
	// builds the module's HTTP API, and its settings are read.
	api         bool
	apiSettings httpapi.Settings
{{- end}}
{{- if .EveryJobs}}
	// jobsEvery is how often the module's periodic jobs run.
	jobsEvery jobs.Every
{{- end}}
{{- range .Gateways}}
{{- if .Own}}
	{{.Name}}Gateway {{.Name}}gateway.Settings
{{- end}}
{{- if and .Standin .Standin.Own}}
	{{.Name}}Standin {{.Name}}standin.Settings
{{- end}}
{{- end}}
	// standins are the gateways replaced by their stand-ins (STANDINS).
	standins map[string]bool
}

// LoadSettings reads the {{.M}} module's settings from r, which the
// composition root makes over the environment, and reports every variable
// that is missing or invalid. standins are the module's gateways to replace
// by their stand-ins: their own settings are not read, their stand-ins' are.
// runsWorker reports whether this process runs the modules' workers (a
// worker or all process, serving, with no stand-ins){{if .Worker}}: only then is the module's
// worker built{{if .WorkerNew.Own}} and its settings read{{end}}{{end}}.
// servesRoutes reports whether this process serves the modules' routes (an
// api or all process){{if .HTTPNew.Own}}: only then is the module's HTTP API built and its
// settings read{{end}}.
// r is a platform type rather than a func, so the assembly receives no
// behaviour (rules.md, rule 2).
{{- if .Settings}}
//
{{- range .Settings}}
//	{{.Var}}: {{.Kind}}
{{- end}}
{{- end}}
{{- range .Gateways}}
{{- if .Own}}
//
// Gateway {{.Name}}{{if .Standin}}, unless replaced{{end}}:
{{- range .Own.Fields}}
//	{{.Var}}: {{.Kind}}
{{- end}}
{{- end}}
{{- if and .Standin .Standin.Own}}
//
// Gateway {{.Name}}'s stand-in, when it replaces the gateway:
{{- range .Standin.Own.Fields}}
//	{{.Var}}: {{.Kind}}
{{- end}}
{{- end}}
{{- end}}
{{- if .WorkerNew.Own}}
//
// The worker, in a process that runs it:
{{- range .WorkerNew.Own.Fields}}
//	{{.Var}}: {{.Kind}}
{{- end}}
{{- end}}
{{- if .HTTPNew.Own}}
//
// The HTTP API, in a process that serves routes:
{{- range .HTTPNew.Own.Fields}}
//	{{.Var}}: {{.Kind}}
{{- end}}
{{- end}}
{{- if .EveryJobs}}
//
// How often its periodic jobs run, each a duration over 0:
{{- range .EveryJobs}}
//	{{.EveryVar}}: default {{quote .EveryDefault}}
{{- end}}
{{- end}}
func LoadSettings(r *env.Reader, standins []string, runsWorker, servesRoutes bool) (Settings, error) {
	s := Settings{standins: map[string]bool{}{{if .Worker}}, worker: runsWorker{{end}}{{if .HTTPNew.Own}}, api: servesRoutes{{end}}}
	for _, g := range standins {
		s.standins[g] = true
	}
{{- with .SecretVars}}
	r.Secret({{range $i, $v := .}}{{if $i}}, {{end}}"{{$v}}"{{end}})
{{- end}}
{{- if .HasSettings}}
	s.app = app.Settings{
{{- range .Settings}}
{{- if .HasDefault}}
		{{.Name}}: env.Default(r, "{{.Var}}", {{quote .Default}}, env.{{.Parser}}),
{{- else}}
		{{.Name}}: env.Required(r, "{{.Var}}", env.{{.Parser}}),
{{- end}}
{{- end}}
	}
{{- end}}
{{- range .Gateways}}
{{- if and .Standin .Standin.Own}}
	if s.standins["{{.Name}}"] {
		s.{{.Name}}Standin = {{.Name}}standin.Settings{
{{- range .Standin.Own.Fields}}
{{- if .HasDefault}}
			{{.Name}}: env.Default(r, "{{.Var}}", {{quote .Default}}, env.{{.Parser}}),
{{- else}}
			{{.Name}}: env.Required(r, "{{.Var}}", env.{{.Parser}}),
{{- end}}
{{- end}}
		}
	}
{{- end}}
{{- if .Own}}
	if !s.standins["{{.Name}}"] {
		s.{{.Name}}Gateway = {{.Name}}gateway.Settings{
{{- range .Own.Fields}}
{{- if .HasDefault}}
			{{.Name}}: env.Default(r, "{{.Var}}", {{quote .Default}}, env.{{.Parser}}),
{{- else}}
			{{.Name}}: env.Required(r, "{{.Var}}", env.{{.Parser}}),
{{- end}}
{{- end}}
		}
	}
{{- end}}
{{- end}}
{{- if .WorkerNew.Own}}
	if runsWorker {
		s.workerSettings = worker.Settings{
{{- range .WorkerNew.Own.Fields}}
{{- if .HasDefault}}
			{{.Name}}: env.Default(r, "{{.Var}}", {{quote .Default}}, env.{{.Parser}}),
{{- else}}
			{{.Name}}: env.Required(r, "{{.Var}}", env.{{.Parser}}),
{{- end}}
{{- end}}
		}
	}
{{- end}}
{{- if .EveryJobs}}
	s.jobsEvery = jobs.Every{
{{- range .EveryJobs}}
		{{.Name}}: env.Default(r, "{{.EveryVar}}", {{quote .EveryDefault}}, env.PositiveDuration),
{{- end}}
	}
{{- end}}
{{- if .HTTPNew.Own}}
	if servesRoutes {
		s.apiSettings = httpapi.Settings{
{{- range .HTTPNew.Own.Fields}}
{{- if .HasDefault}}
			{{.Name}}: env.Default(r, "{{.Var}}", {{quote .Default}}, env.{{.Parser}}),
{{- else}}
			{{.Name}}: env.Required(r, "{{.Var}}", env.{{.Parser}}),
{{- end}}
{{- end}}
		}
	}
{{- end}}
	if err := r.Err(); err != nil {
		return Settings{}, err
	}
{{- if .SettingsCheck}}
	var errs []error
{{- if .Validate}}
	if err := s.app.Validate(); err != nil {
		errs = append(errs, fmt.Errorf("{{.M}} settings: %w", err))
	}
{{- end}}
{{- range .Gateways}}
{{- if and .Own .Own.Validate}}
	if !s.standins["{{.Name}}"] {
		if err := s.{{.Name}}Gateway.Validate(); err != nil {
			errs = append(errs, fmt.Errorf("{{$.M}} gateway {{.Name}} settings: %w", err))
		}
	}
{{- end}}
{{- if and .Standin .Standin.Own .Standin.Own.Validate}}
	if s.standins["{{.Name}}"] {
		if err := s.{{.Name}}Standin.Validate(); err != nil {
			errs = append(errs, fmt.Errorf("{{$.M}} gateway {{.Name}}'s stand-in settings: %w", err))
		}
	}
{{- end}}
{{- end}}
{{- if and .WorkerNew.Own .WorkerNew.Own.Validate}}
	if runsWorker {
		if err := s.workerSettings.Validate(); err != nil {
			errs = append(errs, fmt.Errorf("{{.M}} worker settings: %w", err))
		}
	}
{{- end}}
{{- if and .HTTPNew.Own .HTTPNew.Own.Validate}}
	if servesRoutes {
		if err := s.apiSettings.Validate(); err != nil {
			errs = append(errs, fmt.Errorf("{{.M}} httpapi settings: %w", err))
		}
	}
{{- end}}
	if err := errors.Join(errs...); err != nil {
		return Settings{}, err
	}
{{- end}}
	return s, nil
}
`
