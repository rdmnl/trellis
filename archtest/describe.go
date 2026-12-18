package archtest

import (
	"io"

	"github.com/rdmnl/trellis/archtest/checks"
)

// Describe prints every rule, every list the checks use (the standard
// library classification, rule 9's I/O functions, rule 12's process-wide
// changes…) and every table, as Markdown, for the docs.
func Describe(w io.Writer) error { return checks.Describe(w) }
