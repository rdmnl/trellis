package domain

import "embed"

// templates and greeting are read-only, embedded: no entry needed.
//
//go:embed templates
var templates embed.FS

//go:embed templates/greeting.txt
var greeting string

// greetingBytes can be changed through: it needs an entry.
//
//go:embed templates/greeting.txt
var greetingBytes []byte

// Texts uses the embedded files.
func Texts() (embed.FS, string, []byte) { return templates, greeting, greetingBytes }

// listed had a Globals entry before embeds needed none: it is not stale.
//
//go:embed templates/greeting.txt
var listed string

// Listed returns listed.
func Listed() string { return listed }
