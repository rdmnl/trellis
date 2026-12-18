// Package paging gives a long list a page at a time, in one of two ways; each
// list takes one (go tool scaffold docs lists):
//
//   - by cursor (CursorQuery, CursorPage), for a feed, a public API, a list
//     that grows: every page costs the same however deep, and a row added
//     meanwhile neither hides another nor shows one twice. It has no page
//     numbers and no total.
//   - by page number (NumberQuery, NumberPage), for a table people jump
//     about in ("page 3 of 12"): it has a total, its deep pages cost more,
//     and a row added meanwhile shifts the others.
//
// Its types are data, for a contract to take and return. Over HTTP,
// httpjson.CursorQuery and httpjson.NumberQuery read the queries.
package paging

import (
	"bytes"
	"context"
	"encoding"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"reflect"
	"strings"
	"time"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/problem"
)

const (
	// DefaultSize is how many items a page has when the query does not say.
	DefaultSize = 50
	// MaxSize is the most a client may ask for, unless the list says.
	MaxSize = 100
	// MaxRows is how far into a list page numbers go, unless the list says:
	// the database reads every row before the page.
	MaxRows = 10_000
	// MaxReads is how many times Visible reads for one page.
	MaxReads = 10
)

// CursorQuery asks for the page of a list after a cursor. The zero
// CursorQuery is the first page, of DefaultSize.
type CursorQuery struct {
	// Limit is how many items the page has at most; 0 is DefaultSize.
	Limit int
	// Cursor is the NextCursor of the page before; "" asks for the first.
	Cursor string
	// Sort is the order of the list, one of the names it takes; "" for a
	// list with one order.
	Sort string
}

// CursorPage is one page of a list, and where the next begins.
type CursorPage[T any] struct {
	Items []T `json:"items"`
	// NextCursor is the next page's Cursor; "" on the last page.
	NextCursor string `json:"next_cursor,omitempty"`
}

// NumberQuery asks for a page of a list by its number. The zero NumberQuery
// is the first page, of DefaultSize.
type NumberQuery struct {
	// Page is the page's number, from 1; 0 is 1.
	Page int
	// Size is how many items a page has; 0 is DefaultSize.
	Size int
	// Sort is the order of the list, one of the names it takes; "" for a
	// list with one order.
	Sort string
}

// NumberPage is one page of a list, its number, and how many items the whole
// list has.
type NumberPage[T any] struct {
	Items []T   `json:"items"`
	Page  int   `json:"page"`
	Size  int   `json:"page_size"`
	Total int64 `json:"total"`
}

// Visible returns the page q asks for of a list some of whose items the
// caller may not see, for a check the query itself cannot make (one another
// module answers): it reads a page with read, the store's own, keeps what
// visible returns of it, and reads on from there until the page is full or
// the list ends. visible gets the items read together, and returns those the
// caller may see, in their order:
//
//	return paging.Visible(ctx, q, s.ports.Store.Orders, s.mayRead)
//
// It reads at most MaxReads times, so a caller who may see almost nothing
// does not have the whole list read. A page may then be short, or empty, with
// more to come: only a page with no NextCursor is the last.
//
// Items taken out of the rows before NewCursorPage end the list early: it
// finds no row past the page, though there are more to read.
func Visible[T any](ctx context.Context, q CursorQuery, read func(context.Context, CursorQuery) (CursorPage[T], error),
	visible func(context.Context, []T) ([]T, error)) (CursorPage[T], error) {
	page, most := CursorPage[T]{Items: []T{}, NextCursor: q.Cursor}, q.limit()
	for range MaxReads {
		// No more than the page still takes: the cursor is then always the
		// one after the last item read.
		q.Cursor, q.Limit = page.NextCursor, most-len(page.Items)
		next, err := read(ctx, q)
		if err != nil {
			return CursorPage[T]{}, err
		}
		if len(next.Items) > 0 {
			seen, err := visible(ctx, next.Items)
			if err != nil {
				return CursorPage[T]{}, err
			}
			if len(seen) > len(next.Items) {
				return CursorPage[T]{}, fmt.Errorf("paging: visible returned %d items of %d", len(seen), len(next.Items))
			}
			page.Items = append(page.Items, seen...)
		}
		page.NextCursor = next.NextCursor
		if page.NextCursor == "" || len(page.Items) >= most {
			break
		}
	}
	return page, nil
}

// EndOfTime is a time after every row's: where a list of the newest first
// starts (Key).
func EndOfTime() time.Time { return time.Date(9999, time.December, 31, 0, 0, 0, 0, time.UTC) }

func (q CursorQuery) limit() int {
	if q.Limit <= 0 {
		return DefaultSize
	}
	return min(q.Limit, math.MaxInt32-1)
}

// Fetch is how many rows the store reads for the page: one more than it has,
// which says whether there is another. It is the query's LIMIT.
func (q CursorQuery) Fetch() int32 { return int32(q.limit()) + 1 }

// position is what a cursor holds.
type position struct {
	Sort string          `json:"s,omitempty"`
	Key  json.RawMessage `json:"k"`
}

// Key returns where the page q asks for begins: the key of the last row of
// the page before, or start on the first page. A key holds the values the
// list is ordered by, the last of them unique (the row's ID), so that no two
// rows have the same: an ID alone, or a struct of exported fields. start
// comes before every row, so that one query reads every page:
//
//	type newest struct {
//		CreatedAt time.Time
//		ID        uuid.UUID
//	}
//
//	after, err := paging.Key(q, newest{CreatedAt: paging.EndOfTime(), ID: uuid.Max()})
//	// WHERE (created_at, id) < (@created_at, @id) ORDER BY created_at DESC, id DESC LIMIT @size
//
// Compare whole rows, as above: PostgreSQL then goes to the page by the
// index, while with "@cursor IS NULL OR …" it reads every row before it.
//
// A cursor NewCursorPage did not make, for this list and q.Sort, is refused:
// 422 invalid_input, naming /cursor, invalid_cursor. The client begins again
// at the first page. A cursor is not secret, nor signed: the query still
// says which rows the caller may see.
func Key[K any](q CursorQuery, start K) (K, error) {
	if err := whole(reflect.TypeFor[K]()); err != nil {
		return start, err
	}
	if q.Cursor == "" {
		return start, nil
	}
	key, ok := decode[K](q)
	if !ok {
		return start, problem.Fields(problem.Field{Pointer: "/cursor", Code: problem.CodeInvalidCursor,
			Detail: "not a cursor of this list in this order: begin again at the first page"})
	}
	return key, nil
}

func decode[K any](q CursorQuery) (key K, ok bool) {
	raw, err := base64.RawURLEncoding.DecodeString(q.Cursor)
	if err != nil {
		return key, false
	}
	var p position
	if err := json.Unmarshal(raw, &p); err != nil || p.Sort != q.Sort || hasNUL(p.Key) {
		return key, false
	}
	if err := json.Unmarshal(p.Key, &key); err != nil {
		return key, false
	}
	// What the key does not hold, or the cursor lacks, shows when it is
	// written again: a cursor made before the list's key changed.
	again, err := json.Marshal(key)
	return key, err == nil && bytes.Equal(again, p.Key)
}

// hasNUL reports whether a text in raw holds a NUL, which no text of
// PostgreSQL's does: such a key would fail the query, not match nothing.
func hasNUL(raw []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(raw))
	for {
		t, err := dec.Token()
		if err != nil {
			return err != io.EOF
		}
		if s, ok := t.(string); ok && strings.ContainsRune(s, 0) {
			return true
		}
	}
}

// NewCursorPage returns the page q asks for, from rows, the q.Fetch() rows
// the store read from where Key says: at most q.Limit of them, and the
// cursor of the next page when there is one more. key gives a row's key, as
// Key returns it.
func NewCursorPage[T, K any](q CursorQuery, rows []T, key func(T) K) (CursorPage[T], error) {
	if err := whole(reflect.TypeFor[K]()); err != nil {
		return CursorPage[T]{}, err
	}
	page := CursorPage[T]{Items: rows}
	if rows == nil {
		page.Items = []T{}
	}
	if len(rows) <= q.limit() {
		return page, nil
	}
	page.Items = rows[:q.limit():q.limit()]
	raw, err := json.Marshal(key(page.Items[len(page.Items)-1]))
	if err != nil {
		return CursorPage[T]{}, fmt.Errorf("paging: encode the key of a row: %w", err)
	}
	cursor, err := json.Marshal(position{Sort: q.Sort, Key: raw})
	if err != nil {
		return CursorPage[T]{}, fmt.Errorf("paging: encode a cursor: %w", err)
	}
	page.NextCursor = base64.RawURLEncoding.EncodeToString(cursor)
	return page, nil
}

// whole returns an error for a key type whose values a cursor would not hold
// whole: the pages after the first would begin at the wrong row.
func whole(t reflect.Type) error {
	if t.Kind() != reflect.Struct {
		return nil
	}
	exported := false
	for f := range t.Fields() {
		exported = exported || f.IsExported()
	}
	if !exported && (t.Implements(reflect.TypeFor[json.Marshaler]()) || t.Implements(reflect.TypeFor[encoding.TextMarshaler]())) {
		return nil // a value that writes itself: a time.Time, a netip.Addr
	}
	for f := range t.Fields() {
		if !f.IsExported() || f.Anonymous || f.Tag.Get("json") != "" {
			return fmt.Errorf("paging: the key %s: a cursor cannot hold its field %s: give it an exported name of its own, and no json tag", t, f.Name)
		}
	}
	return nil
}

func (q NumberQuery) page() int { return max(q.Page, 1) }

func (q NumberQuery) size() int {
	if q.Size <= 0 {
		return DefaultSize
	}
	return min(q.Size, math.MaxInt32)
}

// Fetch is how many rows the page has at most: the query's LIMIT.
func (q NumberQuery) Fetch() int32 { return int32(q.size()) }

// Offset is how many rows come before the page: the query's OFFSET.
func (q NumberQuery) Offset() int32 {
	before := q.page() - 1
	if before > math.MaxInt32/q.size() {
		return math.MaxInt32
	}
	return int32(before * q.size())
}

// NewNumberPage returns the page q asks for: items, the rows read from
// q.Offset(), and total, how many the whole list has (its count(*), of the
// same WHERE). A page past the end has no items.
func NewNumberPage[T any](q NumberQuery, items []T, total int64) NumberPage[T] {
	if items == nil {
		items = []T{}
	}
	return NumberPage[T]{Items: items, Page: q.page(), Size: q.size(), Total: total}
}

// MapCursorPage returns p with each of its items as f gives it: a row as the
// contract's type, a contract's as the one sent.
func MapCursorPage[T, U any](p CursorPage[T], f func(T) U) CursorPage[U] {
	return CursorPage[U]{Items: mapped(p.Items, f), NextCursor: p.NextCursor}
}

// MapNumberPage returns p with each of its items as f gives it.
func MapNumberPage[T, U any](p NumberPage[T], f func(T) U) NumberPage[U] {
	return NumberPage[U]{Items: mapped(p.Items, f), Page: p.Page, Size: p.Size, Total: p.Total}
}

func mapped[T, U any](items []T, f func(T) U) []U {
	out := make([]U, len(items))
	for i, it := range items {
		out[i] = f(it)
	}
	return out
}
