package domain

// int twice(int x) { return 2 * x; }
import "C"

import "os"

var counter int

func init() { counter = int(C.twice(1)) }

func Twice() {
	go func() { counter++ }()
	if os.Getenv("X") != "" {
		os.Exit(1)
	}
}
