package fx

import "os"

func Home() string { return os.Getenv("HOME") }
