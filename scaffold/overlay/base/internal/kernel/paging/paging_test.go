package paging_test

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/paging"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/problem"
)

type row struct {
	Name string
	ID   int64
}

type byName struct {
	Name string
	ID   int64
}

func keyOf(r row) byName { return byName(r) }

// read is a store's query: the rows after the page's start, in order.
func read(rows []row, q paging.CursorQuery) (paging.CursorPage[row], error) {
	after, err := paging.Key(q, byName{})
	if err != nil {
		return paging.CursorPage[row]{}, err
	}
	order := func(a, b row) int { return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID)) }
	sorted := slices.SortedFunc(slices.Values(rows), order)
	var got []row
	for _, r := range sorted {
		if order(r, row(after)) > 0 && len(got) < int(q.Fetch()) {
			got = append(got, r)
		}
	}
	return paging.NewCursorPage(q, got, keyOf)
}

// TestEveryRowOnce pages through lists of every length around a page's, whose
// names repeat and hold what JSON and URLs escape, while rows are added
// before and after the page: every row there from the start comes once, in
// order, and the last page has no cursor.
func TestEveryRowOnce(t *testing.T) {
	names := []string{"a", "a", "a<&>", "é ", `"\u0000"`, "+/=?", ""}
	for n := range 12 {
		for size := 1; size <= 4; size++ {
			rows := make([]row, n)
			for i := range rows {
				rows[i] = row{names[i%len(names)], int64(i + 1)}
			}
			want := slices.Clone(rows)
			var got []row
			q := paging.CursorQuery{Limit: size, Sort: "name"}
			for pages := 0; ; pages++ {
				if pages > n+1 {
					t.Fatalf("%d rows by %d: no last page", n, size)
				}
				p, err := read(rows, q)
				if err != nil {
					t.Fatal(err)
				}
				if len(p.Items) == 0 && n > 0 {
					t.Errorf("%d rows by %d: an empty page", n, size)
				}
				got = append(got, p.Items...)
				if p.NextCursor == "" {
					break
				}
				if p.NextCursor != strings.Trim(p.NextCursor, "+/=") {
					t.Errorf("the cursor %q needs escaping in a URL", p.NextCursor)
				}
				q.Cursor = p.NextCursor
				rows = append(rows, row{"", -int64(pages) - 1}) // before every page read
			}
			slices.SortFunc(want, func(a, b row) int { return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID)) })
			if !slices.Equal(got, want) {
				t.Errorf("%d rows by %d: %v, want %v", n, size, got, want)
			}
		}
	}
}

// TestKeyKinds: what stores order by comes back from a cursor as it went in.
func TestKeyKinds(t *testing.T) {
	at := time.Date(2026, 12, 15, 10, 0, 0, 123456000, time.FixedZone("", 3*3600))
	roundTrip(t, uuid.NewV7())
	roundTrip(t, int64(math.MaxInt64))
	roundTrip(t, 0.1)
	roundTrip(t, "n\n\"<")
	roundTrip(t, netip.MustParseAddr("10.0.0.1"))
	if got := trip(t, at); !got.Equal(at) {
		t.Errorf("a time came back %v, want %v", got, at)
	}
	type newest struct {
		CreatedAt time.Time
		ID        uuid.UUID
	}
	want := newest{at.UTC(), uuid.NewV7()}
	roundTrip(t, want)
	if !paging.EndOfTime().After(time.Now().AddDate(1000, 0, 0)) {
		t.Error("EndOfTime is not after every row's time")
	}
}

func roundTrip[K comparable](t *testing.T, k K) {
	t.Helper()
	if got := trip(t, k); got != k {
		t.Errorf("%T came back %v, want %v", k, got, k)
	}
}

func trip[K any](t *testing.T, k K) K {
	t.Helper()
	q := paging.CursorQuery{Limit: 1}
	p, err := paging.NewCursorPage(q, []K{k, k}, func(k K) K { return k })
	if err != nil {
		t.Fatal(err)
	}
	q.Cursor = p.NextCursor
	var start K
	got, err := paging.Key(q, start)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// TestRefusedCursors: a cursor that is not one of the list, in its order, is
// the client's mistake, never a page of something else.
func TestRefusedCursors(t *testing.T) {
	q := paging.CursorQuery{Limit: 1, Sort: "name"}
	page, err := paging.NewCursorPage(q, []row{{"a", 1}, {"b", 2}}, keyOf)
	if err != nil {
		t.Fatal(err)
	}
	enc := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	if good := enc(`{"s":"name","k":{"Name":"a","ID":1}}`); page.NextCursor != good {
		t.Fatalf("cursor %q, want %q", page.NextCursor, good)
	}
	for name, c := range map[string]paging.CursorQuery{
		"not base64":          {Sort: "name", Cursor: "%%%"},
		"not JSON":            {Sort: "name", Cursor: enc("hello")},
		"more after it":       {Sort: "name", Cursor: enc(`{"s":"name","k":{"Name":"a","ID":1}} x`)},
		"cut short":           {Sort: "name", Cursor: page.NextCursor[:len(page.NextCursor)-4]},
		"no key":              {Sort: "name", Cursor: enc(`{"s":"name"}`)},
		"a null key":          {Sort: "name", Cursor: enc(`{"s":"name","k":null}`)},
		"another order's":     {Sort: "-name", Cursor: page.NextCursor},
		"another list's":      {Sort: "name", Cursor: enc(`{"s":"name","k":{"CreatedAt":"2026-01-01T00:00:00Z","ID":1}}`)},
		"a field missing":     {Sort: "name", Cursor: enc(`{"s":"name","k":{"ID":1}}`)},
		"a field more":        {Sort: "name", Cursor: enc(`{"s":"name","k":{"Name":"a","ID":1,"X":2}}`)},
		"a value of another":  {Sort: "name", Cursor: enc(`{"s":"name","k":{"Name":"a","ID":"1"}}`)},
		"a text with NUL":     {Sort: "name", Cursor: enc(`{"s":"name","k":{"Name":"\u0000","ID":1}}`)},
		"a text not in UTF-8": {Sort: "name", Cursor: enc("{\"s\":\"name\",\"k\":{\"Name\":\"\xff\",\"ID\":1}}")},
	} {
		_, err := paging.Key(c, byName{})
		in, ok := errors.AsType[*problem.InvalidInput](err)
		if !ok || len(in.Fields) != 1 || in.Fields[0].Pointer != "/cursor" || in.Fields[0].Code != problem.CodeInvalidCursor {
			t.Errorf("%s: %v", name, err)
		}
	}
}

type (
	hidden   struct{ name string }
	embedded struct {
		time.Time
		ID int64
	}
	tagged struct {
		Name string `json:"-"`
		ID   int64
	}
)

// TestKeysACursorCannotHold: a key that would come back short is an error
// from the first page on, and the service's, not the client's.
func TestKeysACursorCannotHold(t *testing.T) {
	for name, err := range map[string]error{
		"a field not exported": second(paging.Key(paging.CursorQuery{}, hidden{"a"})),
		"an embedded time":     second(paging.Key(paging.CursorQuery{}, embedded{})),
		"a field left out":     second(paging.Key(paging.CursorQuery{}, tagged{})),
		"in the page":          second(paging.NewCursorPage(paging.CursorQuery{}, []int{1}, func(int) hidden { return hidden{} })),
	} {
		if err == nil || problem.Is(err, problem.KindInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	nan := func(float64) float64 { return math.NaN() }
	if _, err := paging.NewCursorPage(paging.CursorQuery{Limit: 1}, []float64{1, 2}, nan); err == nil {
		t.Error("a key JSON cannot write gave no error")
	}
}

func second[T any](_ T, err error) error { return err }

// TestSizes: a query with nothing in it is the first page, and no size or
// number a caller gives overflows the query's LIMIT and OFFSET.
func TestSizes(t *testing.T) {
	for _, c := range []struct {
		got  int32
		want int32
	}{
		{paging.CursorQuery{}.Fetch(), 51},
		{paging.CursorQuery{Limit: -1}.Fetch(), 51},
		{paging.CursorQuery{Limit: 20}.Fetch(), 21},
		{paging.CursorQuery{Limit: math.MaxInt}.Fetch(), math.MaxInt32},
		{paging.NumberQuery{}.Fetch(), 50},
		{paging.NumberQuery{}.Offset(), 0},
		{paging.NumberQuery{Page: 3, Size: 20}.Fetch(), 20},
		{paging.NumberQuery{Page: 3, Size: 20}.Offset(), 40},
		{paging.NumberQuery{Page: math.MaxInt, Size: math.MaxInt}.Fetch(), math.MaxInt32},
		{paging.NumberQuery{Page: math.MaxInt, Size: math.MaxInt}.Offset(), math.MaxInt32},
		{paging.NumberQuery{Page: math.MaxInt, Size: 1}.Offset(), math.MaxInt32},
	} {
		if c.got != c.want {
			t.Errorf("got %d, want %d", c.got, c.want)
		}
	}
}

// TestJSON: a page is sent as documented, with a list even when empty.
func TestJSON(t *testing.T) {
	text := func(n int) string { return fmt.Sprint(n) }
	cur, err := paging.NewCursorPage(paging.CursorQuery{Limit: 1}, []int{1, 2}, func(n int) int { return n })
	if err != nil {
		t.Fatal(err)
	}
	none, err := paging.NewCursorPage(paging.CursorQuery{}, nil, func(n int) int { return n })
	if err != nil {
		t.Fatal(err)
	}
	q := paging.NumberQuery{Page: 2, Size: 1}
	for want, v := range map[string]any{
		`{"items":["1"],"next_cursor":"eyJrIjoxfQ"}`: paging.MapCursorPage(cur, text),
		`{"items":[]}`: none,
		`{"items":["5"],"page":2,"page_size":1,"total":3}`: paging.MapNumberPage(paging.NewNumberPage(q, []int{5}, 3), text),
		`{"items":[],"page":1,"page_size":50,"total":0}`:   paging.NewNumberPage[int](paging.NumberQuery{}, nil, 0),
	} {
		got, err := json.Marshal(v)
		if err != nil || string(got) != want {
			t.Errorf("%s, %v; want %s", got, err, want)
		}
	}
}

// TestVisible pages through lists of which the caller may see all, some or
// nothing: every visible item comes once, in order, no page is over its size
// or takes more than MaxReads reads, and only the list's end has no cursor.
func TestVisible(t *testing.T) {
	const rows = 137
	list := make([]row, rows)
	for i := range list {
		list[i] = row{"n", int64(i + 1)}
	}
	for name, may := range map[string]func(id int64) bool{
		"all":          func(int64) bool { return true },
		"none":         func(int64) bool { return false },
		"every other":  func(id int64) bool { return id%2 == 0 },
		"one in 20":    func(id int64) bool { return id%20 == 0 },
		"the last":     func(id int64) bool { return id == rows },
		"all but one":  func(id int64) bool { return id != 5 },
		"a hidden run": func(id int64) bool { return id < 10 || id > 120 },
	} {
		for _, size := range []int{0, 1, 2, 10, 136, 137, 138} {
			most := cmp.Or(size, paging.DefaultSize)
			var got, want []int64
			for _, r := range list {
				if may(r.ID) {
					want = append(want, r.ID)
				}
			}
			q := paging.CursorQuery{Limit: size}
			for pages := 0; ; pages++ {
				if pages > rows {
					t.Fatalf("%s by %d: no last page", name, size)
				}
				reads := 0
				p, err := paging.Visible(t.Context(), q,
					func(_ context.Context, q paging.CursorQuery) (paging.CursorPage[row], error) {
						reads++
						return read(list, q)
					},
					func(_ context.Context, items []row) ([]row, error) {
						return slices.DeleteFunc(items, func(r row) bool { return !may(r.ID) }), nil
					})
				if err != nil {
					t.Fatal(err)
				}
				if p.Items == nil || len(p.Items) > most || reads > paging.MaxReads {
					t.Errorf("%s by %d: a page of %d (nil: %v) in %d reads", name, size, len(p.Items), p.Items == nil, reads)
				}
				if len(p.Items) < most && p.NextCursor != "" && reads < paging.MaxReads {
					t.Errorf("%s by %d: a short page after only %d reads", name, size, reads)
				}
				for _, r := range p.Items {
					got = append(got, r.ID)
				}
				if p.NextCursor == "" {
					break
				}
				q.Cursor = p.NextCursor
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s by %d: %v, want %v", name, size, got, want)
			}
		}
	}
}

// TestVisibleFails: a page is never given for what could not be read or
// checked, and a cursor of another list is still refused.
func TestVisibleFails(t *testing.T) {
	boom := errors.New("boom")
	list := []row{{"a", 1}, {"b", 2}, {"c", 3}}
	reads := func(_ context.Context, q paging.CursorQuery) (paging.CursorPage[row], error) { return read(list, q) }
	all := func(_ context.Context, items []row) ([]row, error) { return items, nil }
	q := paging.CursorQuery{Limit: 2}
	if p, err := paging.Visible(t.Context(), q, reads, func(context.Context, []row) ([]row, error) { return list, boom }); !errors.Is(err, boom) || len(p.Items) > 0 {
		t.Errorf("a check that fails: %+v, %v", p, err)
	}
	n := 0
	if p, err := paging.Visible(t.Context(), q, func(ctx context.Context, q paging.CursorQuery) (paging.CursorPage[row], error) {
		if n++; n == 2 {
			return paging.CursorPage[row]{}, boom
		}
		return reads(ctx, q)
	}, func(_ context.Context, items []row) ([]row, error) { return items[:1], nil }); !errors.Is(err, boom) || len(p.Items) > 0 {
		t.Errorf("a second read that fails: %+v, %v", p, err)
	}
	if p, err := paging.Visible(t.Context(), q, reads, func(context.Context, []row) ([]row, error) { return list, nil }); err == nil || len(p.Items) > 0 {
		t.Errorf("more items than were read: %+v, %v", p, err)
	}
	if _, err := paging.Visible(t.Context(), paging.CursorQuery{Cursor: "abc"}, reads, all); !problem.Is(err, problem.KindInvalid) {
		t.Errorf("a cursor of no list: %v", err)
	}
}
