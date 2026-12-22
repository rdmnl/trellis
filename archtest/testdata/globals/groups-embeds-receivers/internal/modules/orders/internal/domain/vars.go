package domain

import (
	_ "embed"
	"strings"
)

// A group's variables are each declared on their own: next changes count.
var (
	count int
	next  = func() int { count++; return count }
	total int
	add   = func() int { total++; return total }
)

// Next uses them.
func Next() int { return next() + add() }

type table struct{ *strings.Builder }

type nested struct{ table }

type held struct{ strings.Builder }

type middle struct{ *held }

var (
	builder  = table{&strings.Builder{}}
	deep     = nested{}
	through  = middle{&held{}}
	embedded = held{}
)

// Lengths calls methods promoted through a pointer, which leave the variable
// alone, and one promoted through a value, which takes its address.
func Lengths() int { return builder.Len() + deep.Len() + through.Len() + embedded.Len() }

type counter struct{ n int }

type counterPtr = *counter

func (c counterPtr) inc() { c.n++ }

var aliased counter

// Inc changes aliased: its receiver is a pointer by another name.
func Inc() { aliased.inc() }

//go:embed hello.txt

var spaced string

//go:embed hello.txt
// Said about commented.

// More about it.
var commented string

var (
	//go:embed hello.txt

	grouped string

	// notEmbedded follows one that is.
	notEmbedded string
)

// Texts uses them.
func Texts() string { return spaced + commented + grouped + notEmbedded }
