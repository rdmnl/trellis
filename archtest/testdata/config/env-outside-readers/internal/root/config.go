package root

import (
	"flag"
	"os"
)

func load() string {
	flag.Parse()
	return os.Getenv("ADDR") + os.Args[0]
}
