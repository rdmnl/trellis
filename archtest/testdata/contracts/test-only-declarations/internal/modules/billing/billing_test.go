package billing

import "testing"

type fakeLookup interface {
	Find(id string) Invoice
}

func TestInvoice(t *testing.T) { var _ fakeLookup }
