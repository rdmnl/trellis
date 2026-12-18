package app

type Amount struct{ Cents int64 }

func NewAmount(c int64) Amount { return Amount{Cents: c} }

func (a *Amount) Add(c int64) { a.Cents += c }
