package domain

import (
	"os"
	"unsafe"
)

type Order struct{ ID string }

func _() { _ = os.Getpid }
func _() { _ = unsafe.Sizeof(0) }
