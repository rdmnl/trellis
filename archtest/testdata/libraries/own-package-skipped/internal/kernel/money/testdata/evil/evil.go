package evil

import "os"

var Count int

func init() { Count++ }

func Stop() { os.Exit(1) }
