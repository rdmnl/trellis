package httpjson

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/paging"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/problem"
)

// ListOptions are what a list lets its client ask for. The zero ListOptions
// is a list with one order and paging's sizes.
type ListOptions struct {
	// Size is how many items a page has when the client does not say; 0 is
	// paging.DefaultSize, or MaxSize when that is less.
	Size int
	// MaxSize is the most the client may ask for; 0 is paging.MaxSize, or
	// Size when that is more.
	MaxSize int
	// MaxRows is how far into the list page numbers go; 0 is
	// paging.MaxRows. A cursor goes as far as the list does.
	MaxRows int
	// Sorts are the orders the list takes, by the names the client gives in
	// sort, the default first. With none, sort is not read.
	Sorts []string
}

// CursorQuery reads which page of a list r asks for, by cursor: limit,
// cursor and, with o.Sorts, sort. What o does not allow is refused, naming
// each parameter at fault (422 invalid_input, /limit too_large), never
// changed to what is: a client that asks for 500 items and gets 100 would
// take them for all there are.
//
//	q, err := httpjson.CursorQuery(r, httpjson.ListOptions{})
//	if err != nil {
//		httpjson.Fail(w, r, h.logger, err)
//		return
//	}
//	page, err := h.svc.Orders(r.Context(), q)
func CursorQuery(r *http.Request, o ListOptions) (paging.CursorQuery, error) {
	v := r.URL.Query()
	var bad []problem.Field
	size, most := o.sizes()
	q := paging.CursorQuery{
		Limit:  number(v, "limit", size, most, &bad),
		Cursor: v.Get("cursor"),
		Sort:   o.sort(v, &bad),
	}
	return q, problem.Fields(bad...)
}

// NumberQuery reads which page of a list r asks for, by its number: page,
// page_size and, with o.Sorts, sort. What o does not allow is refused, as
// CursorQuery does, and so is a page past the list's first MaxRows, which
// the database would read every row before.
func NumberQuery(r *http.Request, o ListOptions) (paging.NumberQuery, error) {
	v := r.URL.Query()
	var bad []problem.Field
	size, most := o.sizes()
	rows := o.MaxRows
	if rows <= 0 {
		rows = paging.MaxRows
	}
	q := paging.NumberQuery{Size: number(v, "page_size", size, most, &bad), Sort: o.sort(v, &bad)}
	q.Page = number(v, "page", 1, max(rows/max(q.Size, 1), 1), &bad)
	return q, problem.Fields(bad...)
}

// sizes are the size of a page when the client does not say, and the most
// it may say.
func (o ListOptions) sizes() (size, most int) {
	size, most = o.Size, o.MaxSize
	switch {
	case size <= 0 && most <= 0:
		return paging.DefaultSize, paging.MaxSize
	case size <= 0:
		return min(paging.DefaultSize, most), most
	case most <= 0:
		return size, max(paging.MaxSize, size)
	}
	return min(size, most), most
}

// sort reads the order asked for, the first of o.Sorts when none is.
func (o ListOptions) sort(v url.Values, bad *[]problem.Field) string {
	if len(o.Sorts) == 0 {
		return ""
	}
	s := v.Get("sort")
	switch {
	case s == "":
		return o.Sorts[0]
	case !slices.Contains(o.Sorts, s):
		*bad = append(*bad, problem.Field{Pointer: "/sort", Code: problem.CodeInvalidValue, Detail: "one of " + strings.Join(o.Sorts, ", ")})
	}
	return s
}

// number reads the parameter name, a whole number from 1 to most; without
// one, missing.
func number(v url.Values, name string, missing, most int, bad *[]problem.Field) int {
	s := v.Get(name)
	if s == "" {
		return missing
	}
	n, err := strconv.Atoi(s) // one out of int's range is the nearest in it
	f := problem.Field{Pointer: "/" + name}
	switch {
	case err != nil && !errors.Is(err, strconv.ErrRange):
		f.Code, f.Detail = problem.CodeInvalidFormat, "a whole number"
	case n < 1:
		f.Code, f.Detail = problem.CodeTooSmall, "at least 1"
	case n > most:
		f.Code, f.Detail = problem.CodeTooLarge, "at most "+strconv.Itoa(most)
	default:
		return n
	}
	*bad = append(*bad, f)
	return missing
}
