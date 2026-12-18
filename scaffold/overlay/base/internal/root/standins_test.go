package root

import (
	"slices"
	"strings"
	"testing"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/env"
)

func TestParseStandins(t *testing.T) {
	parse := parseStandins(map[string]bool{"orders/mailer": true, "orders/pricer": false, "billing/bank": true})
	got, err := parse(" orders/mailer, billing/bank,orders/mailer,")
	if err != nil || !slices.Equal(got, []string{"billing/bank", "orders/mailer"}) {
		t.Errorf("parse = %v, %v", got, err)
	}
	if got, err := parse(""); err != nil || len(got) != 0 {
		t.Errorf("empty: %v, %v", got, err)
	}
	_, err = parse("orders/mailer,orders/nope,orders/pricer")
	if err == nil || !strings.Contains(err.Error(), "no gateway orders/nope (the gateways are <module>/<gateway>: billing/bank, orders/mailer, orders/pricer)") ||
		!strings.Contains(err.Error(), "orders/pricer has no stand-in") {
		t.Errorf("unknown and without a stand-in: %v", err)
	}
	if by := standinsByModule([]string{"billing/bank", "orders/mailer", "orders/pricer"}); !slices.Equal(by["orders"], []string{"mailer", "pricer"}) {
		t.Errorf("by module: %v", by)
	}
}

// TestNoStandinsInWorkers: a worker process with stand-ins does not start.
func TestNoStandinsInWorkers(t *testing.T) {
	vars := map[string]string{"PROCESS": "worker", "STANDINS": "x"}
	r := env.NewReader(func(k string) string { return vars[k] })
	readConfig(r)
	if err := r.Err(); err == nil || !strings.Contains(err.Error(), "STANDINS") {
		t.Errorf("a worker with STANDINS: %v", err)
	}
}
