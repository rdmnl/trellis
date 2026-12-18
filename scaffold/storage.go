package main

import (
	"fmt"
	"os"
	"path/filepath"
)

// storageModules are the object-store SDK's modules enable storage
// requires, at the versions this module requires (TestStorageVersions);
// go mod tidy brings the rest.
var storageModules = []string{
	"github.com/aws/aws-sdk-go-v2@v1.49.1",
	"github.com/aws/aws-sdk-go-v2/config@v1.33.30",
	"github.com/aws/aws-sdk-go-v2/credentials@v1.21.11",
	"github.com/aws/aws-sdk-go-v2/service/s3@v1.118.1",
	"github.com/aws/smithy-go@v1.30.0",
}

func (p *project) storage() bool {
	return exists(p.file("internal", "platform", "storage"))
}

// enableStorage turns the storage capability on: an object store for the
// modules that add an objects adapter.
func (p *project) enableStorage() error {
	if p.storage() {
		return fmt.Errorf("storage is already enabled")
	}
	if err := p.checkArchtestTest(); err != nil {
		return err
	}
	if err := os.MkdirAll(p.file("internal", "platform", "storage"), 0o755); err != nil {
		return err
	}
	if err := p.goCmd(append([]string{"get"}, storageModules...)...); err != nil {
		return err
	}
	if err := p.sync(); err != nil {
		return err
	}
	if err := p.goCmd("mod", "tidy"); err != nil {
		return err
	}
	p.note("updated", p.file("go.mod"))
	return nil
}

// addObjects creates module m's objects adapter: its Objects port, and the
// adapter implementing it on the module's handle on the object store.
func (p *project) addObjects(m string) error {
	if !p.storage() {
		return fmt.Errorf("an objects adapter keeps the module's objects in the object store: scaffold enable storage first")
	}
	d := data{Imp: p.modPath, M: m, Tenant: p.tenant}
	if err := p.appendTo(p.moduleFile(m, "internal", "app", "ports.go"), "objectsport", tmplObjectsPort, d); err != nil {
		return err
	}
	dir := p.moduleFile(m, "internal", "adapter", "objects")
	if err := p.create(filepath.Join(dir, "objects.go"), "objects", tmplObjects, d); err != nil {
		return err
	}
	if p.tenant != "" {
		return p.create(filepath.Join(dir, "global.go"), "objects_global", tmplObjectsGlobal, d)
	}
	return nil
}

const tmplObjectsPort = `
// Objects keeps the {{.M}} module's files in the object store. Its
// methods are in the module's terms (SaveExport, ExportLink), and
// objects.Objects implements them.
type Objects interface {
	// Add the methods the Service needs.
}
`

const tmplObjects = `// Package objects is the {{.M}} module's app.Objects: its files, in the
// object store, through the module's handle (storage.Bucket). The handle
// builds every key: the module names objects, and its objects are
// {{if .Tenant}}its own and its {{.Tenant}}'s, or the global ones global.go declares{{else}}its own{{end}}.
// Hand a client a presigned link (PresignGet, PresignPut, PresignPart for
// an upload in parts) rather than streaming large files through the
// service.
package objects

import (
	"{{.Imp}}/internal/modules/{{.M}}/internal/app"
	"{{.Imp}}/internal/platform/storage"
)

// Objects is the {{.M}} module's app.Objects.
type Objects struct {
	bucket *storage.Bucket
}

var _ app.Objects = (*Objects)(nil)

// New returns the Objects on bucket, the module's handle on the store.
func New(bucket *storage.Bucket) *Objects {
	return &Objects{bucket: bucket}
}
`

const tmplObjectsGlobal = `package objects

// Global returns the names of the module's objects of no {{.Tenant}}, each
// with why: templates, defaults, what every {{.Tenant}} shares. A name ending in
// / covers every name under it. Every other object is a {{.Tenant}}'s, stored
// only for the {{.Tenant}} of the context; one with no {{.Tenant}} is an error.
func Global() map[string]string {
	return map[string]string{}
}
`

// tmplStorageCheck is the archtest check of the storage capability: no
// package but the platform's storage package imports an object-storage
// SDK, so every object goes through a module's handle, under its prefix.
const tmplStorageCheck = `package archtest

import (
	"strings"

	"github.com/rdmnl/trellis/archtest/engine"
)

// objectStoreSDKs are the import paths of object-storage SDKs, by prefix.
var objectStoreSDKs = []string{
	"github.com/aws/aws-sdk-go-v2/service/s3",
	"github.com/aws/aws-sdk-go-v2/feature/s3",
	"github.com/aws/aws-sdk-go/service/s3",
	"github.com/minio/minio-go",
	"cloud.google.com/go/storage",
	"github.com/Azure/azure-sdk-for-go/sdk/storage",
	"gocloud.dev/blob",
}

// objectsStayInStorage is the scaffold's check of the storage capability:
// only internal/platform/storage, and its tests' storagetest, import an
// object-storage SDK. Every object then goes through a module's handle,
// which builds its key under the module's prefix{{if .Tenant}} and its {{.Tenant}}'s{{end}}: the
// store's credentials reach every key, so this is what keeps modules{{if .Tenant}}
// and {{.Tenant}}s{{end}} apart.
func objectsStayInStorage(r *engine.Repo) []engine.Violation {
	var vs []engine.Violation
	for _, p := range r.SortedPkgs() {
		if p.Rel == "internal/platform/storage" || strings.HasPrefix(p.Rel, "internal/platform/storage/") {
			continue
		}
		for _, f := range p.Files {
			for _, imp := range f.ImportPaths() {
				for _, sdk := range objectStoreSDKs {
					if imp.Path == sdk || strings.HasPrefix(imp.Path, sdk+"/") {
						vs = append(vs, engine.Violation{Rule: "scaffold-storage", Check: "objects", Pkg: p.Rel, Pos: r.Pos(imp.Pos),
							Msg: "imports the object-storage SDK " + imp.Path,
							Fix: "keep objects through the module's handle: scaffold adapter <module> objects, and the storage.Bucket it gets (go tool scaffold docs storage)"})
					}
				}
			}
		}
	}
	return vs
}
`
