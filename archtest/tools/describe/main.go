// Command describe prints every rule, list and table of the archtest module
// as Markdown, for the docs:
//
//	go run ./tools/describe > RULES.md
package main

import (
	"fmt"
	"os"

	"github.com/rdmnl/trellis/archtest"
)

func main() {
	if err := archtest.Describe(os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "describe:", err)
		os.Exit(1)
	}
}
