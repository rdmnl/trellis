package main

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
)

// defaultImage is the test container's image when scaffold postgres-image
// has not set another.
const defaultImage = "postgres:18-alpine"

// testImage is a Docker image reference with a tag, a digest, or both:
// never the implicit latest, so every machine and CI run the same server.
var testImage = regexp.MustCompile(`^[a-z0-9]+(?:[._-][a-z0-9]+)*(?::[0-9]+)?(?:/[a-z0-9]+(?:[._-][a-z0-9]+)*)*(?::[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?(?:@sha256:[a-f0-9]{64})?$`)

var (
	imageConst = regexp.MustCompile(`(?m)^const Image = "([^"]+)"\r?$`)
	extEntry   = regexp.MustCompile(`\{Name: "([a-z0-9_-]+)", Version: "([0-9][0-9A-Za-z.]*)"\}`)
)

// extensionName is a PostgreSQL extension's name, as its control file names
// it.
var extensionName = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,62}$`)

// extensionVersion is the least version of an extension a service takes:
// numbers, dotted.
var extensionVersion = regexp.MustCompile(`^[0-9]+(\.[0-9]+)*$`)

type extension struct{ Name, Version string }

func (p *project) imagePath() string {
	return p.file("internal", "platform", "postgres", "postgrestest", "image_gen.go")
}

func (p *project) extensionsPath() string {
	return p.file("internal", "platform", "postgres", "extensions_gen.go")
}

// readPostgresOptions reads back the test image and the extensions sync
// last wrote.
func (p *project) readPostgresOptions() error {
	p.image = defaultImage
	if src, err := os.ReadFile(p.imagePath()); err == nil {
		if m := imageConst.FindSubmatch(src); m != nil {
			p.image = string(m[1])
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	p.extensions = nil
	src, err := os.ReadFile(p.extensionsPath())
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, m := range extEntry.FindAllSubmatch(src, -1) {
		p.extensions = append(p.extensions, extension{Name: string(m[1]), Version: string(m[2])})
	}
	return nil
}

// setPostgresImage sets the image of postgrestest's container.
func (p *project) setPostgresImage(image string) error {
	if !p.postgres() {
		return fmt.Errorf("postgres-image sets the image of the test PostgreSQL server: enable postgres first")
	}
	if !testImage.MatchString(image) || !strings.ContainsAny(image, ":@") {
		return fmt.Errorf("image %q: a Docker image with a tag or a digest (pgvector/pgvector:0.8.1-pg18, postgres@sha256:...), never the implicit latest", image)
	}
	if err := p.readPostgresOptions(); err != nil {
		return err
	}
	p.image = image
	return p.sync()
}

// addPostgresExtension declares an extension the service needs, at version
// or later, or changes the version of one it declares.
func (p *project) addPostgresExtension(name, version string) error {
	if !p.postgres() {
		return fmt.Errorf("postgres-extension declares a PostgreSQL extension: enable postgres first")
	}
	if !extensionName.MatchString(name) {
		return fmt.Errorf("extension %q: its name, as CREATE EXTENSION takes it (vector, pg_trgm)", name)
	}
	if !extensionVersion.MatchString(version) {
		return fmt.Errorf("extension version %q: the least version the service takes, dotted numbers (0.8)", version)
	}
	if err := p.readPostgresOptions(); err != nil {
		return err
	}
	i := slices.IndexFunc(p.extensions, func(e extension) bool { return e.Name == name })
	if i >= 0 {
		p.extensions[i].Version = version
	} else {
		p.extensions = append(p.extensions, extension{Name: name, Version: version})
		slices.SortFunc(p.extensions, func(a, b extension) int { return strings.Compare(a.Name, b.Name) })
	}
	return p.sync()
}

// syncPostgresOptions writes the test image and the extensions.
func (p *project) syncPostgresOptions() error {
	d := data{Image: p.image, Extensions: p.extensions}
	if err := p.generate(p.imagePath(), "postgres_image", tmplPostgresImage, d); err != nil {
		return err
	}
	return p.generate(p.extensionsPath(), "postgres_extensions", tmplPostgresExtensions, d)
}

const tmplPostgresImage = `package postgrestest

// Image is the PostgreSQL image of the test container (scaffold
// postgres-image <image> sets it): one with every extension the service
// declares.
const Image = "{{.Image}}"
`

const tmplPostgresExtensions = `package postgres

// Extensions are the PostgreSQL extensions the service needs, each at its
// version or later (scaffold postgres-extension <name> <version>).
// cmd/migrate checks them; postgrestest creates them in each test
// database, as the admin step does in production.
func Extensions() []Extension {
	return []Extension{
{{- range .Extensions}}
		{Name: "{{.Name}}", Version: "{{.Version}}"},
{{- end}}
	}
}
`
