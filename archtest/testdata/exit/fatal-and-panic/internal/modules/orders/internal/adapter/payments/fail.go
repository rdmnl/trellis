package payments

import (
	"log"
	"os"
)

func mustKey(k string) string {
	if k == "" {
		panic("no key")
	}
	return k
}

func die() {
	log.Fatal("bye")
	os.Exit(1)
}
