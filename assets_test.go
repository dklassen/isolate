package main

import (
	"encoding/json"
	"errors"
	iofs "io/fs"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/dklassen/isolate/internal/agent"
)

// wantProfiles is every bundled profile and its exact file list: a
// positive list, so credentials (pi's auth.json, claude's .credentials.json),
// runtime state, or a static models.json can't slip in unnoticed: pi's
// models.json is written each run from the profile's model allowlist.
var wantProfiles = map[string][]string{
	"agents/pi/profiles/default": {
		"initial/agent/settings.json",
		"managed/agent/APPEND_SYSTEM.md",
	},
	// No APPEND_SYSTEM.md, and no WithSharedInstructions in its agent's
	// Profiles: the ablated model never sees isolate's instructions.
	"agents/pi/profiles/ablated": {
		"initial/agent/settings.json",
	},
	// No .credentials.json or .claude.json: each folder logs in once and
	// claude writes both itself. A shipped copy would share one login, and
	// one account's IDs, across every folder.
	"agents/claude/profiles/default": {
		"initial/settings.json",
	},
}

func TestProfilesHoldExactlyTheirFiles(t *testing.T) {
	assets := bundledAssets()
	profiles, err := iofs.Glob(assets, "agents/*/profiles/*")
	if err != nil {
		t.Fatal(err)
	}
	for _, tmpl := range profiles {
		if _, ok := wantProfiles[tmpl]; !ok {
			t.Errorf("%s is not in wantProfiles; list its files there", tmpl)
		}
	}
	for tmpl, want := range wantProfiles {
		got := filesUnder(t, assets, tmpl)
		if !slices.Equal(got, want) {
			t.Errorf("%s holds %q, want %q", tmpl, got, want)
		}
	}
}

// A profile's initial settings leave alone what isolate decides elsewhere.
func TestProfileSettingsDeclareNothingIsolateOwns(t *testing.T) {
	assets := bundledAssets()
	for tmpl := range wantProfiles {
		data, err := iofs.ReadFile(assets, path.Join(tmpl, "initial/agent/settings.json"))
		if errors.Is(err, iofs.ErrNotExist) {
			continue // not every profile has initial settings
		}
		if err != nil {
			t.Fatal(err)
		}
		var settings map[string]json.RawMessage
		if err := json.Unmarshal(data, &settings); err != nil {
			t.Fatalf("%s settings.json: %v", tmpl, err)
		}
		for key, why := range map[string]string{
			"packages":        "pi would install them outside the image's lockfile",
			"defaultModel":    "the start model is the profile's Default in internal/agent",
			"defaultProvider": "the start model is the profile's Default in internal/agent",
		} {
			if _, ok := settings[key]; ok {
				t.Errorf("%s settings.json sets %s: %s", tmpl, key, why)
			}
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

// Every profile dir has an entry in its agent's Profiles (internal/agent),
// where its settings live, and every entry has a dir of files.
func TestProfileDirsMatchAgentRegistry(t *testing.T) {
	assets := bundledAssets()
	dirs, err := iofs.Glob(assets, "agents/*/profiles/*")
	if err != nil {
		t.Fatal(err)
	}
	agentDirs, err := iofs.Glob(assets, "agents/*")
	if err != nil {
		t.Fatal(err)
	}
	agents, err := agent.Builtin()
	if err != nil {
		t.Fatal(err)
	}
	var registered []string
	for _, dir := range agentDirs {
		ag, err := agents.Lookup(path.Base(dir))
		if err != nil {
			t.Fatal(err)
		}
		for name := range ag.Profiles {
			registered = append(registered, path.Join(dir, "profiles", name))
		}
	}
	slices.Sort(dirs)
	slices.Sort(registered)
	if !slices.Equal(dirs, registered) {
		t.Errorf("profile dirs %q, but the agent registry lists %q", dirs, registered)
	}
}
