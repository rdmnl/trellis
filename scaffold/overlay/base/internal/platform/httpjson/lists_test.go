package httpjson_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/paging"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/problem"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/httpjson"
)

// faults is what err refuses, as "/pointer code" each.
func faults(t *testing.T, err error) (out string) {
	t.Helper()
	if err == nil {
		return ""
	}
	in, ok := errors.AsType[*problem.InvalidInput](err)
	if !ok {
		t.Fatalf("not a refusal of the input: %v", err)
	}
	for _, f := range in.Fields {
		out += f.Pointer + " " + string(f.Code) + " " + f.Detail + ";"
	}
	return out
}

func TestCursorQuery(t *testing.T) {
	sorts := httpjson.ListOptions{Sorts: []string{"newest", "name"}}
	for _, c := range []struct {
		query  string
		o      httpjson.ListOptions
		want   paging.CursorQuery
		faults string
	}{
		{"", httpjson.ListOptions{}, paging.CursorQuery{Limit: 50}, ""},
		{"limit=&cursor=", httpjson.ListOptions{}, paging.CursorQuery{Limit: 50}, ""},
		{"limit=100&cursor=abc&sort=x", httpjson.ListOptions{}, paging.CursorQuery{Limit: 100, Cursor: "abc"}, ""},
		{"", sorts, paging.CursorQuery{Limit: 50, Sort: "newest"}, ""},
		{"sort=name", sorts, paging.CursorQuery{Limit: 50, Sort: "name"}, ""},
		{"limit=101", httpjson.ListOptions{}, paging.CursorQuery{}, "/limit too_large at most 100;"},
		{"limit=0", httpjson.ListOptions{}, paging.CursorQuery{}, "/limit too_small at least 1;"},
		{"limit=99999999999999999999", httpjson.ListOptions{}, paging.CursorQuery{}, "/limit too_large at most 100;"},
		{"limit=-99999999999999999999", httpjson.ListOptions{}, paging.CursorQuery{}, "/limit too_small at least 1;"},
		{"limit=ten&sort=price", sorts, paging.CursorQuery{}, "/limit invalid_format a whole number;/sort invalid_value one of newest, name;"},
		{"", httpjson.ListOptions{MaxSize: 20}, paging.CursorQuery{Limit: 20}, ""},
		{"", httpjson.ListOptions{Size: 200}, paging.CursorQuery{Limit: 200}, ""},
		{"limit=201", httpjson.ListOptions{Size: 200}, paging.CursorQuery{}, "/limit too_large at most 200;"},
		{"limit=500", httpjson.ListOptions{Size: 10, MaxSize: 500}, paging.CursorQuery{Limit: 500}, ""},
	} {
		got, err := httpjson.CursorQuery(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/orders?"+c.query, nil), c.o)
		if f := faults(t, err); f != c.faults || (err == nil && got != c.want) {
			t.Errorf("?%s with %+v: %+v, %q; want %+v, %q", c.query, c.o, got, f, c.want, c.faults)
		}
	}
}

func TestNumberQuery(t *testing.T) {
	for _, c := range []struct {
		query  string
		o      httpjson.ListOptions
		want   paging.NumberQuery
		faults string
	}{
		{"", httpjson.ListOptions{}, paging.NumberQuery{Page: 1, Size: 50}, ""},
		{"page=3&page_size=20", httpjson.ListOptions{}, paging.NumberQuery{Page: 3, Size: 20}, ""},
		{"page=200", httpjson.ListOptions{}, paging.NumberQuery{Page: 200, Size: 50}, ""},
		{"page=201", httpjson.ListOptions{}, paging.NumberQuery{}, "/page too_large at most 200;"},
		{"page=201", httpjson.ListOptions{MaxRows: 1_000_000}, paging.NumberQuery{Page: 201, Size: 50}, ""},
		{"page=2", httpjson.ListOptions{MaxRows: 10}, paging.NumberQuery{}, "/page too_large at most 1;"},
		{"page=0&page_size=101", httpjson.ListOptions{}, paging.NumberQuery{}, "/page_size too_large at most 100;/page too_small at least 1;"},
		{"sort=b", httpjson.ListOptions{Sorts: []string{"a", "b"}}, paging.NumberQuery{Page: 1, Size: 50, Sort: "b"}, ""},
	} {
		got, err := httpjson.NumberQuery(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/orders?"+c.query, nil), c.o)
		if f := faults(t, err); f != c.faults || (err == nil && got != c.want) {
			t.Errorf("?%s with %+v: %+v, %q; want %+v, %q", c.query, c.o, got, f, c.want, c.faults)
		}
	}
}
