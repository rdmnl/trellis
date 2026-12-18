package domain

import "unsafe"

type Order struct{ ID string }

func _() { _ = unsafe.Sizeof(0) }
