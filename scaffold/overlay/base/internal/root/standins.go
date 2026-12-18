package root

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Stand-ins replace gateways (STANDINS), to run a use case without the
// outside systems it reaches: in a command, or in a process serving routes
// that a deployment never sends traffic to (GET /readyz fails). Never in
// background work: it pulls its own work, so it would take real jobs and
// lose their results.

// parseStandins parses STANDINS: gateways by the names GET /readyz uses,
// <module>/<gateway>, comma-separated, each with a stand-in.
func parseStandins(known map[string]bool) func(string) ([]string, error) {
	return func(s string) ([]string, error) {
		var names, unknown, without []string
		for name := range strings.SplitSeq(s, ",") {
			name = strings.TrimSpace(name)
			hasStandin, ok := known[name]
			switch {
			case name == "":
			case !ok:
				unknown = append(unknown, name)
			case !hasStandin:
				without = append(without, name)
			case !slices.Contains(names, name):
				names = append(names, name)
			}
		}
		var errs []error
		if len(unknown) > 0 {
			errs = append(errs, fmt.Errorf("no gateway %s (the gateways are <module>/<gateway>: %s)",
				strings.Join(unknown, ", "), orNone(slices.Sorted(maps.Keys(known)))))
		}
		if len(without) > 0 {
			errs = append(errs, fmt.Errorf("%s has no stand-in (scaffold standin <module> <gateway> writes one)", strings.Join(without, ", ")))
		}
		if err := errors.Join(errs...); err != nil {
			return nil, err
		}
		slices.Sort(names)
		return names, nil
	}
}

func orNone(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

// standinsByModule groups standins by module: orders/mailer is the mailer
// gateway of orders.
func standinsByModule(standins []string) map[string][]string {
	by := map[string][]string{}
	for _, name := range standins {
		m, g, _ := strings.Cut(name, "/")
		by[m] = append(by[m], g)
	}
	return by
}

// errStandins is GET /readyz's answer while stand-ins replace gateways.
var errStandins = errors.New("stand-ins replace gateways (STANDINS): a deployment sends this process no traffic")

// standinsCheck is the readiness check that always fails with stand-ins.
func standinsCheck(context.Context) error { return errStandins }
