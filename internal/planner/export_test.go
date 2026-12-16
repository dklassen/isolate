package planner

import (
	iofs "io/fs"
	"time"
)

// NewForTest builds a Planner with overridden dependencies for black-box
// tests in planner_test. It lives in an _test.go file, so it is compiled
// only into the test binary and never ships in the isolate binary.
func NewForTest(lookPath func(string) (string, error), now func() time.Time, templates iofs.FS) Planner {
	p := New(templates)
	if lookPath != nil {
		p.lookPath = lookPath
	}
	if now != nil {
		p.now = now
	}
	return p
}
