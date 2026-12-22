package assembly

import "example.com/fx/internal/platform/bus"

type parts struct{ Bus *bus.Bus }

// Parts gives the bus through an embedded field.
type Parts struct{ parts }

func Give() Parts { return Parts{} }

type shared = bus.Bus

// Aliased is a bus itself, by an unexported name.
type Aliased struct{ *shared }

func GiveAliased() Aliased { return Aliased{} }
