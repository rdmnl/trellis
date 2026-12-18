package domain

import (
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"example.com/fx/internal/kernel/money"
)

var ErrClosed = errors.New("closed")

var ErrWrapped = fmt.Errorf("wrapped: %w", io.EOF)

var ErrRefused = money.Refused("refused")

var ErrRefusedLate = money.Refused(strings.ToUpper("late"))

var ErrRefusedAgain = ErrRefused.Again("again")

var ErrLocal = refusal("local")

// Sentinels that are other sentinels: a kernel's, an outside package's
// error, one of this package's.
var ErrUnpaid = money.ErrUnpaid

var ErrEOF = io.EOF

var ErrShut = ErrClosed

func refusal(c string) error { return errors.New(c) }

var idPattern = regexp.MustCompile("^[a-z]+$")

var _ fmt.Stringer = (*Order)(nil)

func (o *Order) String() string { return o.ID }

var transitions = map[string]string{"new": "paid"}

var counter int

var cache = map[string]int{}

func init() { counter = 1 }

func Bump() {
	counter++
	cache["x"] = 1
	_ = idPattern
	_ = transitions
}
