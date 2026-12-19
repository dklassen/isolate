package main

import (
	"embed"
	iofs "io/fs"
)

// The directive lives here, at the module root, because go:embed can't reach
// up into assets/ from internal/planner.
//
//go:embed assets/agents/*/profiles assets/shared
var bundled embed.FS

// bundledAssets is the planner's view of the files stores are built from:
// agents/<agent>/profiles/<name>/{initial,managed} and shared/, shipped inside
// the binary so creating a store needs no repo checkout.
func bundledAssets() iofs.FS {
	sub, err := iofs.Sub(bundled, "assets")
	must(err)
	return sub
}
