package assembly

import "example.com/fx/internal/platform/run"

type resource struct{}

func (*resource) Shut() {}

func all(yield func(*resource) bool) { yield(&resource{}) }

// shut converts all's elements, not all itself, which is what rule 2 is on.
func shut() {
	var s run.Shutter
	for s = range all {
		s.Shut()
	}
}
