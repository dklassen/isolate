package planner

import (
	iofs "io/fs"
	"time"

	"github.com/dklassen/isolate/internal/service"
)

// NewForTest builds a Planner with overridden dependencies for black-box
// tests in planner_test. It runs New's checks and returns their error. It
// lives in an _test.go file, so it is compiled only into the test binary and
// never ships in the isolate binary.
func NewForTest(lookPath func(string) (string, error), now func() time.Time, assets iofs.FS, agents Agents, services ...service.Service) (Planner, error) {
	p, err := New(assets, agents, services...)
	if err != nil {
		return Planner{}, err
	}
	if lookPath != nil {
		p.lookPath = lookPath
	}
	if now != nil {
		p.now = now
	}
	return p, nil
}
