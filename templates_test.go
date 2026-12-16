package main

import (
	"encoding/json"
	"errors"
	iofs "io/fs"
	"path"
	"slices"
	"strings"
	"testing"
)

// wantTemplates is every bundled template and its exact file list: a
// positive list, so credentials (pi's auth.json, claude's .credentials.json),
// runtime state, or a models.json among the initial files can't slip in
// unnoticed.
var wantTemplates = map[string][]string{
	// shared-instructions: runs get assets/shared/AGENTS.md as the agent's
	// instructions file (pi's agent/AGENTS.md, claude's CLAUDE.md).
	"agents/pi/templates/default": {
		"initial/agent/settings.json",
		"managed/agent/APPEND_SYSTEM.md",
		"managed/agent/models.json",
		"shared-instructions",
	},
	// No shared-instructions or APPEND_SYSTEM.md: the ablated model never
	// sees isolate's instructions.
	"agents/pi/templates/ablated": {
		"initial/agent/settings.json",
		"managed/agent/models.json",
	},
	// No .credentials.json or .claude.json: each folder logs in once and
	// claude writes both itself. A shipped copy would share one login, and
	// one account's IDs, across every folder.
	"agents/claude/templates/default": {
		"initial/settings.json",
		"shared-instructions",
	},
}

// bundledAssets is the embedded tree, so the tests pin what ships in the
// binary, not just what is on disk.
func bundledAssets(t *testing.T) iofs.FS {
	t.Helper()
	return bundledTemplates()
}

func TestTemplatesHoldExactlyTheirFiles(t *testing.T) {
	assets := bundledAssets(t)
	templates, err := iofs.Glob(assets, "agents/*/templates/*")
	if err != nil {
		t.Fatal(err)
	}
	for _, tmpl := range templates {
		if _, ok := wantTemplates[tmpl]; !ok {
			t.Errorf("%s is not in wantTemplates; list its files there", tmpl)
		}
	}
	for tmpl, want := range wantTemplates {
		got := filesUnder(t, assets, tmpl)
		if !slices.Equal(got, want) {
			t.Errorf("%s holds %q, want %q", tmpl, got, want)
		}
	}
}

func TestTemplateSettingsDeclareNoPackages(t *testing.T) {
	assets := bundledAssets(t)
	for tmpl := range wantTemplates {
		data, err := iofs.ReadFile(assets, path.Join(tmpl, "initial/agent/settings.json"))
		if errors.Is(err, iofs.ErrNotExist) {
			continue // not every template has initial settings
		}
		if err != nil {
			t.Fatal(err)
		}
		var settings map[string]json.RawMessage
		if err := json.Unmarshal(data, &settings); err != nil {
			t.Fatalf("%s settings.json: %v", tmpl, err)
		}
		// pi installs declared packages into the store at startup, outside
		// the image's lockfile.
		if _, ok := settings["packages"]; ok {
			t.Errorf("%s settings.json declares packages", tmpl)
		}
	}
}

// filesUnder lists the regular files under root in fsys, relative to root,
// sorted; a missing root lists nothing.
func filesUnder(t *testing.T, fsys iofs.FS, root string) []string {
	t.Helper()
	var files []string
	err := iofs.WalkDir(fsys, root, func(p string, d iofs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			files = append(files, strings.TrimPrefix(p, root+"/"))
		}
		return nil
	})
	if err != nil && !errors.Is(err, iofs.ErrNotExist) {
		t.Fatal(err)
	}
	slices.Sort(files)
	return files
}
