package tenant

// All is restricted.
func All() int { return 1 }

// Filter has a field of the same name, which is not.
type Filter struct{ All bool }
