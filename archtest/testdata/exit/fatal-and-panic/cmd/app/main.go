package main

import (
	"os"

	"example.com/fx/internal/root"
)

var version string

func main() {
	root.Main(version)
	os.Exit(0)
}
