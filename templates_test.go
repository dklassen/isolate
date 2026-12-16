package main

import (
	"bytes"
	"encoding/json"
	"errors"
	iofs "io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"testing"
)

// wantTemplates is every bundled template and its exact file list: a
// positive list, so auth.json, runtime state, or a models.json among the initial files can't
// slip in unnoticed.
var wantTemplates = map[string][]string{
	"agents/pi/templates/default": {
		"initial/agent/AGENTS.md",
		"initial/agent/settings.json",
		"managed/agent/APPEND_SYSTEM.md",
		"managed/agent/models.json",
	},
	// No AGENTS.md or APPEND_SYSTEM.md: the ablated model never sees pi's
	// memory file or isolate's instructions.
	"agents/pi/templates/ablated": {
		"initial/agent/settings.json",
		"managed/agent/models.json",
	},
}

// agentSkillCopies are the per-agent skills dirs that still duplicate
// assets/shared/skills; each shared skill must match its copy byte for byte.
var agentSkillCopies = []string{
	"assets/agents/claude/config/home/skills",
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

func TestSharedSkillsMatchAgentCopies(t *testing.T) {
	shared := os.DirFS("assets/shared/skills")
	skills, err := iofs.ReadDir(shared, ".")
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range agentSkillCopies {
		for _, skill := range skills {
			// only skill dirs are synced; a stray file is not a skill.
			if skill.IsDir() {
				assertSameTree(t, shared, os.DirFS(dir), skill.Name(), dir)
			}
		}
	}
}

// assertSameTree fails unless root holds the same files with the same bytes
// in want and got; gotName names got in messages.
func assertSameTree(t *testing.T, want, got iofs.FS, root, gotName string) {
	t.Helper()
	wantFiles := filesUnder(t, want, root)
	if gotFiles := filesUnder(t, got, root); !slices.Equal(gotFiles, wantFiles) {
		t.Errorf("%s/%s holds %q, want %q", gotName, root, gotFiles, wantFiles)
		return
	}
	for _, f := range wantFiles {
		a, err := iofs.ReadFile(want, path.Join(root, f))
		if err != nil {
			t.Fatal(err)
		}
		b, err := iofs.ReadFile(got, path.Join(root, f))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(a, b) {
			t.Errorf("%s/%s/%s differs", gotName, root, f)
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
