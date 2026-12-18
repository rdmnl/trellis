package payments

import "fmt"

func (a *Adapter) Describe() string {
	if s, ok := a.b.(fmt.Stringer); ok {
		return s.String()
	}
	return fmt.Sprint(a.b)
}
