package money

type Money struct{ Amount int64 }

// Refusal is a sentinel error kernel code builds from constants.
type Refusal struct{ Code string }

func (r Refusal) Error() string { return r.Code }

func Refused(code string) Refusal { return Refusal{Code: code} }

// ErrUnpaid is a refusal every module may answer with.
var ErrUnpaid = Refused("unpaid")

func (r Refusal) Again(code string) Refusal { return Refusal{Code: code} }
