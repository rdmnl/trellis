package billing

func NewInvoice(id string) Invoice { return Invoice{ID: id} }

func (i Invoice) Total() int64 { return 0 }

type Lookup interface {
	Find(id string) Invoice
}
