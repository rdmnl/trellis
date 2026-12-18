// Command archcheck runs every check of rules.md on a Go module from outside it, with
// the tables given as JSON. Repositories run archtest.Run in a test instead;
// this is for trying the checks on code that does not require archtest yet.
//
//	go run ./tools/archcheck -dir ../some-repo -tables tables.json
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/rdmnl/trellis/archtest"
)

func main() {
	dir := flag.String("dir", ".", "root of the Go module to check")
	tablesPath := flag.String("tables", "", "JSON file with the archtest.Tables")
	flag.Parse()
	code, err := run(*dir, *tablesPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "archcheck:", err)
		os.Exit(2)
	}
	os.Exit(code)
}

func run(dir, tablesPath string) (int, error) {
	var tables archtest.Tables
	if tablesPath != "" {
		data, err := os.ReadFile(tablesPath)
		if err != nil {
			return 0, err
		}
		if err := json.Unmarshal(data, &tables); err != nil {
			return 0, fmt.Errorf("%s: %w", tablesPath, err)
		}
	}
	vs, err := archtest.Check(dir, tables)
	if err != nil {
		return 0, err
	}
	for _, v := range vs {
		fmt.Println(v.String())
	}
	if len(vs) > 0 {
		fmt.Printf("\n%d violation(s)\n", len(vs))
		return 1, nil
	}
	fmt.Println("ok: no violations")
	return 0, nil
}
