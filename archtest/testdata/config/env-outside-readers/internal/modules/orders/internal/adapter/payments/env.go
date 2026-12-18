package payments

import "os"

func key() string { return os.Getenv("PAYMENTS_KEY") }
