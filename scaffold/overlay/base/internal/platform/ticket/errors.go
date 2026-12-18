package ticket

import "github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/ticketerr"

// The errors of Open, in a file of their own: ticket.go imports the
// tenant's kernel package, which a project names its own way, so an import
// beside it would not stay sorted.
var (
	// ErrInvalid is returned by Open for a string that is not a ticket the
	// module sealed for the purpose, with one of the keys. It is
	// ticketerr.ErrInvalid, which an app can name.
	ErrInvalid = ticketerr.ErrInvalid
	// ErrExpired is returned by Open for a ticket that was valid until a
	// time now past. It is ticketerr.ErrExpired, which an app can name.
	ErrExpired = ticketerr.ErrExpired
)
