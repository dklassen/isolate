package main

import (
	"embed"
	iofs "io/fs"
)

// The directive lives here, at the module root, because go:embed can't reach
// up into assets/ from internal/planner.
//
//go:embed assets/agents/*/templates assets/shared
var bundled embed.FS

// bundledTemplates is the planner's view of the bundled templates:
// agents/<agent>/templates/<name>/{initial,managed} and shared/skills, shipped
// inside the binary so creating a store needs no repo checkout.
func bundledTemplates() iofs.FS {
	sub, err := iofs.Sub(bundled, "assets")
	must(err)
	return sub
}
