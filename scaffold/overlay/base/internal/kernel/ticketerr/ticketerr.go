// Package ticketerr names why a module's Tickets.Open fails, so its app
// tells the cases apart with errors.Is: a ticket that has expired, which a
// client may answer by asking for a fresh one, from one that is not a
// ticket of the module for the purpose, which is refused.
package ticketerr

import "errors"

var (
	// ErrInvalid: the string is not a ticket the module sealed for the
	// purpose with one of its keys (another module's or purpose's, changed,
	// or no ticket at all).
	ErrInvalid = errors.New("ticket: not a ticket of this module and purpose")
	// ErrExpired: the ticket was valid until a time now past.
	ErrExpired = errors.New("ticket: expired")
)
