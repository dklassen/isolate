package planner_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	iofs "io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/dklassen/isolate/internal/container"
	"github.com/dklassen/isolate/internal/planner"
)

var errUnreadable = errors.New("unreadable")

// stateAssets is a minimal bundled-profiles tree: pi's default profile and
// one shared skill.
func stateAssets() fstest.MapFS {
	return fstest.MapFS{
		"agents/pi/profiles/default/initial/agent/notes.md":         {Data: []byte("# memory\n")},
		"agents/pi/profiles/default/initial/agent/settings.json":    {Data: []byte("{}")},
		"agents/pi/profiles/default/managed/agent/APPEND_SYSTEM.md": {Data: []byte("shipped\n")},
		"shared/skills/grill-me/SKILL.md":                           {Data: []byte("grill\n")},
	}
}

// failingFS fails to open one file, to interrupt writing the initial files partway.
type failingFS struct {
	iofs.FS
	fail string
}

func (f failingFS) Open(name string) (iofs.File, error) {
	if name == f.fail {
		return nil, errUnreadable
	}
	return f.FS.Open(name) //nolint:wrapcheck // a transparent test wrapper
}

// stateEnv points the store root at a temp dir and returns it plus a fresh,
// empty folder to run.
func stateEnv(t *testing.T) (dataHome, folder string) {
	t.Helper()
	dataHome = t.TempDir()
	t.Setenv("XDG_DATA_HOME", dataHome)
	folder = filepath.Join(t.TempDir(), "folder")
	if err := os.Mkdir(folder, 0o750); err != nil {
		t.Fatal(err)
	}
	return dataHome, folder
}

func planWith(t *testing.T, profiles iofs.FS, req planner.RunRequest) (planner.Planned, error) {
	t.Helper()
	okLookPath := func(string) (string, error) { return "/usr/bin/container", nil }
	if req.Agent == "" {
		req.Agent = "pi"
	}
	// open has no firewall, so store tests see no firewall log mount.
	if req.Network == "" {
		req.Network = "open"
	}
	return planner.NewForTest(okLookPath, nil, profiles, fixtureAgents(t), fixtureServer()).Plan(t.Context(), req) //nolint:wrapcheck // test helper
}

func mustPlan(t *testing.T, profiles iofs.FS, req planner.RunRequest) planner.Planned {
	t.Helper()
	pl, err := planWith(t, profiles, req)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	return pl
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPlanCreatesCentralStore(t *testing.T) {
	dataHome, folder := stateEnv(t)
	pi, err := fixtureAgents(t).Lookup("pi")
	if err != nil {
		t.Fatal(err)
	}

	pl := mustPlan(t, stateAssets(), planner.RunRequest{Folder: folder})

	resolved, err := filepath.EvalSymlinks(folder)
	if err != nil {
		t.Fatal(err)
	}
	projects := filepath.Join(dataHome, "isolate", "projects")
	key := storeKey(resolved)
	if want := filepath.Join(projects, key, "pi", "default"); pl.StateDir != want {
		t.Fatalf("StateDir = %s, want %s", pl.StateDir, want)
	}
	if !slices.Contains(pl.Spec.Mounts, container.Mount{Host: pl.StateDir, Target: pi.ConfigDir}) {
		t.Fatalf("mounts %v lack the store at %s", pl.Spec.Mounts, pi.ConfigDir)
	}
	for file, want := range map[string]string{
		"agent/notes.md":                 "# memory\n",
		"agent/settings.json":            "{}",
		"agent/APPEND_SYSTEM.md":         "shipped\n",
		"agent/skills/grill-me/SKILL.md": "grill\n",
	} {
		if got := readFile(t, filepath.Join(pl.StateDir, file)); got != want {
			t.Errorf("%s = %q, want %q", file, got, want)
		}
	}
	if got := readFile(t, filepath.Join(projects, key, "path")); got != resolved+"\n" {
		t.Errorf("path file = %q, want %q", got, resolved+"\n")
	}
	if entries, err := os.ReadDir(folder); err != nil || len(entries) != 0 {
		t.Errorf("folder holds %v (err %v), want it untouched", entries, err)
	}
}

func TestPlanKeepsInitialFilesAndRestoresManagedOnes(t *testing.T) {
	_, folder := stateEnv(t)
	first := mustPlan(t, stateAssets(), planner.RunRequest{Folder: folder})
	store := first.StateDir

	writeFile(t, filepath.Join(store, filepath.FromSlash("agent/notes.md")), "learned\n")
	writeFile(t, filepath.Join(store, filepath.FromSlash("agent/APPEND_SYSTEM.md")), "hand edit\n")
	writeFile(t, filepath.Join(store, filepath.FromSlash("agent/skills/grill-me/stale.md")), "stale\n")
	writeFile(t, filepath.Join(store, filepath.FromSlash("agent/skills/mine/SKILL.md")), "mine\n")

	second := mustPlan(t, stateAssets(), planner.RunRequest{Folder: folder})

	if second.StateDir != store {
		t.Fatalf("StateDir = %s on rerun, want %s", second.StateDir, store)
	}
	if got := readFile(t, filepath.Join(store, filepath.FromSlash("agent/notes.md"))); got != "learned\n" {
		t.Errorf("initial notes.md = %q, want the agent's memory kept", got)
	}
	if got := readFile(t, filepath.Join(store, filepath.FromSlash("agent/APPEND_SYSTEM.md"))); got != "shipped\n" {
		t.Errorf("managed APPEND_SYSTEM.md = %q, want it restored", got)
	}
	if _, err := os.Stat(filepath.Join(store, filepath.FromSlash("agent/skills/grill-me/stale.md"))); !errors.Is(err, iofs.ErrNotExist) {
		t.Errorf("stale file in a shipped skill survived (err %v)", err)
	}
	if got := readFile(t, filepath.Join(store, filepath.FromSlash("agent/skills/mine/SKILL.md"))); got != "mine\n" {
		t.Errorf("agent-created skill = %q, want it kept", got)
	}
}

func TestPlanStoreKeyFollowsSymlinks(t *testing.T) {
	_, folder := stateEnv(t)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(folder, link); err != nil {
		t.Fatal(err)
	}
	direct := mustPlan(t, stateAssets(), planner.RunRequest{Folder: folder})
	viaLink := mustPlan(t, stateAssets(), planner.RunRequest{Folder: link})
	if direct.StateDir != viaLink.StateDir {
		t.Fatalf("StateDir via symlink = %s, want %s", viaLink.StateDir, direct.StateDir)
	}
}

func TestPlanExplicitConfigBypassesStore(t *testing.T) {
	dataHome, folder := stateEnv(t)
	config := t.TempDir()

	pl := mustPlan(t, stateAssets(), planner.RunRequest{Folder: folder, Config: config})
	if pl.StateDir != "" {
		t.Errorf("StateDir = %s, want none with an explicit config", pl.StateDir)
	}
	if entries, err := os.ReadDir(config); err != nil || len(entries) != 0 {
		t.Errorf("explicit config holds %v (err %v), want nothing written into it", entries, err)
	}

	_, err := planWith(t, stateAssets(), planner.RunRequest{Folder: folder, Config: filepath.Join(config, "typo")})
	if err == nil {
		t.Error("Plan with a missing explicit config succeeded, want the typo guard")
	}
	if _, err := os.Stat(filepath.Join(dataHome, "isolate", "projects")); !errors.Is(err, iofs.ErrNotExist) {
		t.Errorf("stores exist (err %v), want it never created with an explicit config", err)
	}
}

// A profile with no files in the assets builds no store: the fixture holds
// only pi's.
func TestPlanProfileWithoutFilesGetsNoStore(t *testing.T) {
	_, folder := stateEnv(t)
	pl := mustPlan(t, stateAssets(), planner.RunRequest{Folder: folder, Agent: "claude"})
	if pl.StateDir != "" {
		t.Fatalf("StateDir = %s, want none for a profile without files", pl.StateDir)
	}
}

func TestPlanInterruptedInitialWriteIsFinishedNextRun(t *testing.T) {
	_, folder := stateEnv(t)
	broken := failingFS{FS: stateAssets(), fail: "agents/pi/profiles/default/initial/agent/settings.json"}

	if _, err := planWith(t, broken, planner.RunRequest{Folder: folder}); !errors.Is(err, errUnreadable) {
		t.Fatalf("Plan err = %v, want the initial write to fail", err)
	}
	pl := mustPlan(t, stateAssets(), planner.RunRequest{Folder: folder})
	for file, want := range map[string]string{"agent/settings.json": "{}", "agent/notes.md": "# memory\n"} {
		if got := readFile(t, filepath.Join(pl.StateDir, filepath.FromSlash(file))); got != want {
			t.Errorf("%s after an interrupted initial write = %q, want %q", file, got, want)
		}
	}
}

// A store dir that exists before its initial files (claude's projects mount
// creates one) still gets them, keeping what is already there.
func TestPlanWritesInitialFilesIntoExistingStoreDir(t *testing.T) {
	dataHome, folder := stateEnv(t)
	resolved, err := filepath.EvalSymlinks(folder)
	if err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(dataHome, "isolate", "projects", storeKey(resolved), "pi", "default")
	writeFile(t, filepath.Join(store, filepath.FromSlash("agent/notes.md")), "already here\n")

	mustPlan(t, stateAssets(), planner.RunRequest{Folder: folder})

	if got := readFile(t, filepath.Join(store, filepath.FromSlash("agent/settings.json"))); got != "{}" {
		t.Errorf("settings.json = %q, want the initial files written", got)
	}
	if got := readFile(t, filepath.Join(store, filepath.FromSlash("agent/notes.md"))); got != "already here\n" {
		t.Errorf("notes.md = %q, want the existing file kept", got)
	}
}

// Initial files are written once: one the agent deleted stays deleted.
func TestPlanWritesInitialFilesOnlyOnce(t *testing.T) {
	_, folder := stateEnv(t)
	store := mustPlan(t, stateAssets(), planner.RunRequest{Folder: folder}).StateDir
	notesMD := filepath.Join(store, filepath.FromSlash("agent/notes.md"))
	if err := os.Remove(notesMD); err != nil {
		t.Fatal(err)
	}
	mustPlan(t, stateAssets(), planner.RunRequest{Folder: folder})
	if _, err := os.Stat(notesMD); !errors.Is(err, iofs.ErrNotExist) {
		t.Errorf("deleted notes.md came back (err %v), want initial files written once", err)
	}
}

// replaceWithSymlink swaps path in the store for a link to target, as an
// agent inside the container could.
func replaceWithSymlink(t *testing.T, path, target string) {
	t.Helper()
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

// The agent can write anywhere in its store; a link it plants must not turn
// isolate's managed-file sync writes into writes on the host.
func TestPlanManagedReplacesPlantedFileLink(t *testing.T) {
	_, folder := stateEnv(t)
	store := mustPlan(t, stateAssets(), planner.RunRequest{Folder: folder}).StateDir
	victim := filepath.Join(t.TempDir(), "victim")
	writeFile(t, victim, "host data\n")
	appendSystem := filepath.Join(store, filepath.FromSlash("agent/APPEND_SYSTEM.md"))
	replaceWithSymlink(t, appendSystem, victim)

	mustPlan(t, stateAssets(), planner.RunRequest{Folder: folder})

	if got := readFile(t, victim); got != "host data\n" {
		t.Errorf("host file = %q, want it untouched", got)
	}
	info, err := os.Lstat(appendSystem)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Mode().IsRegular() || readFile(t, appendSystem) != "shipped\n" {
		t.Errorf("APPEND_SYSTEM.md is %v, want the link replaced by the shipped file", info.Mode())
	}
}

func TestPlanManagedNeverWritesThroughPlantedDirLinks(t *testing.T) {
	for _, dir := range []string{"agent", "agent/skills"} {
		t.Run(dir, func(t *testing.T) {
			_, folder := stateEnv(t)
			store := mustPlan(t, stateAssets(), planner.RunRequest{Folder: folder}).StateDir
			outside := t.TempDir()
			replaceWithSymlink(t, filepath.Join(store, dir), outside)

			// The rerun replaces the link with a real dir and writes there.
			mustPlan(t, stateAssets(), planner.RunRequest{Folder: folder})

			if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
				t.Errorf("host dir holds %v (err %v), want it untouched", entries, err)
			}
			if got := readFile(t, filepath.Join(store, filepath.FromSlash("agent/skills/grill-me/SKILL.md"))); got != "grill\n" {
				t.Errorf("skill = %q, want the store repaired", got)
			}
		})
	}
}

// Nothing the agent does to a managed path in its store may stop later
// runs of the folder.
func TestPlanManagedRepairsWhatTheAgentChanged(t *testing.T) {
	for name, damage := range map[string]func(t *testing.T, store string){
		"read-only file": func(t *testing.T, store string) {
			t.Helper()
			if err := os.Chmod(filepath.Join(store, filepath.FromSlash("agent/models.json")), 0o400); err != nil {
				t.Fatal(err)
			}
		},
		"dir where a file belongs": func(t *testing.T, store string) {
			t.Helper()
			p := filepath.Join(store, filepath.FromSlash("agent/APPEND_SYSTEM.md"))
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(p, "inner"), "x")
		},
		"file where a dir belongs": func(t *testing.T, store string) {
			t.Helper()
			p := filepath.Join(store, filepath.FromSlash("agent/skills/grill-me"))
			if err := os.RemoveAll(p); err != nil {
				t.Fatal(err)
			}
			writeFile(t, p, "x")
		},
		"read-only dir": func(t *testing.T, store string) {
			t.Helper()
			//nolint:gosec // mimics an agent making its own dir read-only; a dir needs x to stay listable
			if err := os.Chmod(filepath.Join(store, "agent"), 0o500); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, folder := stateEnv(t)
			store := mustPlan(t, stateAssets(), planner.RunRequest{Folder: folder}).StateDir
			models := readFile(t, filepath.Join(store, "agent", "models.json"))
			damage(t, store)

			mustPlan(t, stateAssets(), planner.RunRequest{Folder: folder})

			for file, want := range map[string]string{
				"agent/models.json":              models,
				"agent/APPEND_SYSTEM.md":         "shipped\n",
				"agent/skills/grill-me/SKILL.md": "grill\n",
			} {
				if got := readFile(t, filepath.Join(store, filepath.FromSlash(file))); got != want {
					t.Errorf("%s = %q, want %q", file, got, want)
				}
			}
		})
	}
}

func TestPlanManagedLeavesNoTempFiles(t *testing.T) {
	_, folder := stateEnv(t)
	store := mustPlan(t, stateAssets(), planner.RunRequest{Folder: folder}).StateDir
	mustPlan(t, stateAssets(), planner.RunRequest{Folder: folder})
	for _, f := range filesUnderDir(t, store) {
		if strings.Contains(f, ".isolate-") {
			t.Errorf("leftover temp file %s", f)
		}
	}
}

func TestPlanProfileKeysItsOwnStore(t *testing.T) {
	_, folder := stateEnv(t)
	tmpls := stateAssets()
	tmpls["agents/pi/profiles/ablated/initial/agent/settings.json"] = &fstest.MapFile{Data: []byte(`{"ablated":true}`)}

	pl := mustPlan(t, tmpls, planner.RunRequest{Folder: folder, Profile: "ablated"})

	if filepath.Base(pl.StateDir) != "ablated" {
		t.Fatalf("StateDir = %s, want it keyed by the profile", pl.StateDir)
	}
	if got := readFile(t, filepath.Join(pl.StateDir, filepath.FromSlash("agent/settings.json"))); got != `{"ablated":true}` {
		t.Errorf("settings.json = %q, want the ablated profile's", got)
	}
	if _, err := os.Stat(filepath.Join(pl.StateDir, filepath.FromSlash("agent/notes.md"))); !errors.Is(err, iofs.ErrNotExist) {
		t.Errorf("notes.md from another profile leaked into the ablated store (err %v)", err)
	}
}

// A profile name is one bundled profile dir, never a path: ".", ".." or a
// name with a separator would point the store at a parent of other stores
// (".." is the whole folder's entry, claude's credentials included) or at
// another agent's profile.
func TestPlanProfileMustNameOneBundledProfile(t *testing.T) {
	for _, tmpl := range []string{
		".",
		"..",
		"../default",
		"../../claude/profiles/default",
		"default/initial",
		"default/",
		"/default",
	} {
		t.Run(tmpl, func(t *testing.T) {
			dataHome, folder := stateEnv(t)
			_, err := planWith(t, claudeAssets(), planner.RunRequest{Folder: folder, Profile: tmpl})
			if err == nil || !strings.Contains(err.Error(), strconv.Quote(tmpl)) {
				t.Fatalf("Plan err = %v, want it to name profile %q", err, tmpl)
			}
			if _, err := os.Stat(filepath.Join(dataHome, "isolate", "projects")); !errors.Is(err, iofs.ErrNotExist) {
				t.Errorf("stores exist (err %v), want nothing created", err)
			}
		})
	}
}

func TestPlanUnknownProfileFailsBeforeCreatingAnything(t *testing.T) {
	dataHome, folder := stateEnv(t)

	_, err := planWith(t, stateAssets(), planner.RunRequest{Folder: folder, Profile: "ablatd"})
	if err == nil || !strings.Contains(err.Error(), `"ablatd"`) {
		t.Fatalf("Plan err = %v, want it to name the unknown profile", err)
	}
	if _, err := os.Stat(filepath.Join(dataHome, "isolate", "projects")); !errors.Is(err, iofs.ErrNotExist) {
		t.Errorf("stores exist (err %v), want nothing created", err)
	}
}

// storeKey restates the store key scheme on purpose: changing it orphans
// every existing store, so a change must show up as a test change too.
func storeKey(resolvedFolder string) string {
	sum := sha256.Sum256([]byte(resolvedFolder))
	return filepath.Base(resolvedFolder) + "-" + hex.EncodeToString(sum[:8])
}

func TestPlanClaudeGetsPerFolderProjectsDir(t *testing.T) {
	dataHome := t.TempDir()
	t.Setenv("XDG_DATA_HOME", dataHome)
	claude, err := fixtureAgents(t).Lookup("claude")
	if err != nil {
		t.Fatal(err)
	}
	shared := realTempDir(t)
	writeFile(t, filepath.Join(shared, "projects", "-workspace", "memory", "MEMORY.md"), "shared\n")

	projectsHost := func(folder string) string {
		t.Helper()
		resolved, err := filepath.EvalSymlinks(folder)
		if err != nil {
			t.Fatal(err)
		}
		return filepath.Join(dataHome, "isolate", "projects", storeKey(resolved), "claude", "default", "projects")
	}
	var hosts []string
	for _, name := range []string{"a", "b"} {
		folder := filepath.Join(t.TempDir(), name)
		if err := os.Mkdir(folder, 0o750); err != nil {
			t.Fatal(err)
		}
		pl := mustPlan(t, claudeAssets(), planner.RunRequest{Folder: folder, Agent: "claude", Config: shared})

		want := []container.Mount{
			{Host: pl.AbsTarget, Target: "/workspace"},
			{Host: shared, Target: claude.ConfigDir},
			{Host: projectsHost(folder), Target: claude.ProjectsDir},
		}
		if !slices.Equal(pl.Spec.Mounts, want) {
			t.Fatalf("mounts = %v, want %v (projects nested after the shared config)", pl.Spec.Mounts, want)
		}
		if info, err := os.Stat(want[2].Host); err != nil || !info.IsDir() {
			t.Fatalf("projects dir %s not created (err %v)", want[2].Host, err)
		}
		hosts = append(hosts, want[2].Host)
	}
	if hosts[0] == hosts[1] {
		t.Fatalf("two folders share projects dir %s", hosts[0])
	}
	if got := filesUnderDir(t, shared); !slices.Equal(got, []string{"projects/-workspace/memory/MEMORY.md"}) {
		t.Errorf("shared config holds %q, want it untouched", got)
	}
}

// A run without --config mounts the whole store, so the agent can swap its
// projects dir for a link to any host dir; a later --config run, which mounts
// only that projects dir, must mount a real dir in the store, not the link.
func TestPlanClaudeProjectsDirReplacesPlantedLink(t *testing.T) {
	_, folder := stateEnv(t)
	store := mustPlan(t, claudeAssets(), planner.RunRequest{Folder: folder, Agent: "claude"}).StateDir
	outside := t.TempDir()
	projects := filepath.Join(store, "projects")
	replaceWithSymlink(t, projects, outside)

	pl := mustPlan(t, claudeAssets(), planner.RunRequest{Folder: folder, Agent: "claude", Config: realTempDir(t)})

	if got := pl.Spec.Mounts[len(pl.Spec.Mounts)-1].Host; got != projects {
		t.Fatalf("projects mount host = %s, want %s", got, projects)
	}
	if info, err := os.Lstat(projects); err != nil || !info.IsDir() {
		t.Errorf("projects dir is %v (err %v), want the link replaced by a real dir", info, err)
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Errorf("host dir holds %v (err %v), want it untouched", entries, err)
	}
}

// claudeAssets adds a claude default profile to stateAssets.
func claudeAssets() fstest.MapFS {
	tmpls := stateAssets()
	tmpls["agents/claude/profiles/default/initial/settings.json"] = &fstest.MapFile{Data: []byte(`{"model":"opus"}`)}
	tmpls["shared/AGENTS.md"] = &fstest.MapFile{Data: []byte("# isolate\n")}
	return tmpls
}

// With a profile, claude's whole config dir is the folder's store: login,
// settings, .claude.json and transcripts all persist per folder in one mount,
// and transcripts kept by earlier runs (when only projects/ was mounted)
// carry over, since that dir is the same one inside the store.
func TestPlanClaudeProfileMountsStoreAsConfigDir(t *testing.T) {
	dataHome, folder := stateEnv(t)
	claude, err := fixtureAgents(t).Lookup("claude")
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(folder)
	if err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(dataHome, "isolate", "projects", storeKey(resolved), "claude", "default")
	earlier := filepath.Join(store, "projects", "-workspace", "s.jsonl")
	writeFile(t, earlier, "earlier\n")

	pl := mustPlan(t, claudeAssets(), planner.RunRequest{Folder: folder, Agent: "claude"})

	if pl.StateDir != store {
		t.Fatalf("StateDir = %s, want %s", pl.StateDir, store)
	}
	want := []container.Mount{
		{Host: pl.AbsTarget, Target: "/workspace"},
		{Host: store, Target: claude.ConfigDir},
	}
	if !slices.Equal(pl.Spec.Mounts, want) {
		t.Fatalf("mounts = %v, want %v (no projects mount: the store already holds it)", pl.Spec.Mounts, want)
	}
	for file, body := range map[string]string{
		"settings.json":               `{"model":"opus"}`,
		"CLAUDE.md":                   "# isolate\n",
		"skills/grill-me/SKILL.md":    "grill\n",
		"projects/-workspace/s.jsonl": "earlier\n",
	} {
		if got := readFile(t, filepath.Join(store, filepath.FromSlash(file))); got != body {
			t.Errorf("%s = %q, want %q", file, got, body)
		}
	}
}

func TestPlanClaudeWithoutConfigStillGetsProjectsDir(t *testing.T) {
	_, folder := stateEnv(t)
	claude, err := fixtureAgents(t).Lookup("claude")
	if err != nil {
		t.Fatal(err)
	}
	pl := mustPlan(t, stateAssets(), planner.RunRequest{Folder: folder, Agent: "claude"})
	if len(pl.Spec.Mounts) != 2 || pl.Spec.Mounts[1].Target != claude.ProjectsDir {
		t.Fatalf("mounts = %v, want only the folder and its projects dir", pl.Spec.Mounts)
	}
}

func filesUnderDir(t *testing.T, root string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(root, func(p string, d iofs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		files = append(files, filepath.ToSlash(strings.TrimPrefix(p, root+string(filepath.Separator))))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// ablatedAssets adds a second pi profile to stateAssets.
func ablatedAssets() fstest.MapFS {
	tmpls := stateAssets()
	tmpls["agents/pi/profiles/ablated/initial/agent/settings.json"] = &fstest.MapFile{Data: []byte(`{"ablated":true}`)}
	return tmpls
}

// A misspelled profile fails even when an explicit config means the store
// would not be used.
func TestPlanUnknownProfileFailsWithExplicitConfig(t *testing.T) {
	_, folder := stateEnv(t)

	_, err := planWith(t, ablatedAssets(), planner.RunRequest{Folder: folder, Profile: "ablatd", Config: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), `"ablatd"`) {
		t.Fatalf("Plan err = %v, want it to name the unknown profile", err)
	}
}

// A plan that fails a later check must not leave a store behind.
func TestPlanFailingChecksCreateNoState(t *testing.T) {
	for name, req := range map[string]planner.RunRequest{
		"missing secrets file":     {SecretsFiles: []string{filepath.Join(t.TempDir(), "missing.env")}},
		"missing firewall log dir": {FirewallLog: filepath.Join(t.TempDir(), "missing")},
		"missing container binary": {},
		"config-file pi lacks":     {ConfigFile: filepath.Join(t.TempDir(), "claude.json")},
	} {
		t.Run(name, func(t *testing.T) {
			dataHome, folder := stateEnv(t)
			req.Folder = folder
			lookPath := func(string) (string, error) { return "/usr/bin/container", nil }
			if name == "missing container binary" {
				lookPath = func(string) (string, error) { return "", iofs.ErrNotExist }
			}
			req.Agent, req.Network = "pi", "ollama"
			if _, err := planner.NewForTest(lookPath, nil, stateAssets(), fixtureAgents(t), fixtureServer()).Plan(t.Context(), req); err == nil {
				t.Fatal("Plan succeeded, want the check to fail")
			}
			if _, err := os.Stat(filepath.Join(dataHome, "isolate", "projects")); !errors.Is(err, iofs.ErrNotExist) {
				t.Errorf("stores exist (err %v), want nothing created", err)
			}
			if _, err := os.Stat(filepath.Join(dataHome, "isolate", "firewall")); !errors.Is(err, iofs.ErrNotExist) {
				t.Errorf("firewall log dir exists (err %v), want nothing created", err)
			}
		})
	}
}

// instructionsAssets adds the shared instructions file and pi's ablated
// profile, which has them off in the agent registry.
func instructionsAssets() fstest.MapFS {
	tmpls := ablatedAssets()
	tmpls["shared/AGENTS.md"] = &fstest.MapFile{Data: []byte("# isolate\nrules\n")}
	return tmpls
}

// Every agent gets the one shared AGENTS.md, at the path it reads, rewritten
// on every run over whatever is there (notes belong in memory/, not here); a
// profile that doesn't opt in gets none.
func TestPlanWritesSharedInstructions(t *testing.T) {
	_, folder := stateEnv(t)
	store := mustPlan(t, instructionsAssets(), planner.RunRequest{Folder: folder}).StateDir
	agentsMD := filepath.Join(store, filepath.FromSlash("agent/AGENTS.md"))
	if got := readFile(t, agentsMD); got != "# isolate\nrules\n" {
		t.Fatalf("AGENTS.md = %q, want the shared instructions", got)
	}
	writeFile(t, agentsMD, "# my notes\nlearned\n")
	mustPlan(t, instructionsAssets(), planner.RunRequest{Folder: folder})
	if got := readFile(t, agentsMD); got != "# isolate\nrules\n" {
		t.Errorf("AGENTS.md = %q, want the shared instructions back", got)
	}

	ablated := mustPlan(t, instructionsAssets(), planner.RunRequest{Folder: folder, Profile: "ablated"}).StateDir
	if _, err := os.Stat(filepath.Join(ablated, filepath.FromSlash("agent/AGENTS.md"))); !errors.Is(err, iofs.ErrNotExist) {
		t.Errorf("ablated store got the shared instructions (err %v)", err)
	}
}

// Settings live in the agent registry, so a profile dir it doesn't list is
// refused before anything is written, never run with guessed settings.
func TestPlanRefusesProfileMissingFromAgentRegistry(t *testing.T) {
	dataHome, folder := stateEnv(t)
	tmpls := stateAssets()
	tmpls["agents/pi/profiles/unlisted/initial/agent/settings.json"] = &fstest.MapFile{Data: []byte("{}")}

	_, err := planWith(t, tmpls, planner.RunRequest{Folder: folder, Profile: "unlisted"})

	if err == nil || !strings.Contains(err.Error(), "is not a profile of agent") {
		t.Errorf("Plan err = %v, want it refused as no profile of the agent", err)
	}
	if _, err := os.Stat(filepath.Join(dataHome, "isolate", "projects")); !errors.Is(err, iofs.ErrNotExist) {
		t.Errorf("isolate dir exists (err %v), want nothing created", err)
	}
}

// Without --firewall-log, a run with a firewall keeps its log in isolate's
// own data dir, beside the stores, so no entry point has to remember the flag.
func TestPlanLogsFirewallToDataDirByDefault(t *testing.T) {
	dataHome, folder := stateEnv(t)

	pl := mustPlan(t, stateAssets(), planner.RunRequest{Folder: folder, Network: "ollama"})

	// The run log dir is resolved; t.TempDir may sit behind a symlink (macOS).
	resolvedData, err := filepath.EvalSymlinks(dataHome)
	if err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(resolvedData, "isolate", "firewall")
	if got := filepath.Dir(pl.RunLogDir); got != parent {
		t.Fatalf("run log dir %q is not in %q", pl.RunLogDir, parent)
	}
	info, err := os.Stat(parent)
	if err != nil {
		t.Fatalf("firewall log dir: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o700 {
		t.Errorf("firewall log dir mode = %o, want 700: it sits in isolate's private data dir", perm)
	}
	if _, err := os.Stat(pl.RunLogDir); err != nil {
		t.Fatalf("run log dir was not created: %v", err)
	}
	if !slices.Contains(pl.Spec.Mounts, container.Mount{Host: pl.RunLogDir, Target: "/var/log/isolate"}) {
		t.Fatalf("mounts = %+v, want the run log dir at /var/log/isolate", pl.Spec.Mounts)
	}
}

// A run with no firewall has nothing to log, so it gets no log dir unless
// --firewall-log asks for one.
func TestPlanWithoutFirewallLogsNothingByDefault(t *testing.T) {
	for _, mode := range []string{"open", "host"} {
		t.Run(mode, func(t *testing.T) {
			dataHome, folder := stateEnv(t)

			pl := mustPlan(t, stateAssets(), planner.RunRequest{Folder: folder, Network: mode})

			if pl.RunLogDir != "" {
				t.Errorf("RunLogDir = %q, want none", pl.RunLogDir)
			}
			if _, err := os.Stat(filepath.Join(dataHome, "isolate", "firewall")); !errors.Is(err, iofs.ErrNotExist) {
				t.Errorf("firewall log dir exists (err %v), want none created", err)
			}
		})
	}
}

// --firewall-log still wins over the default.
func TestPlanFirewallLogFlagOverridesDefault(t *testing.T) {
	dataHome, folder := stateEnv(t)
	logs, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	pl := mustPlan(t, stateAssets(), planner.RunRequest{Folder: folder, Network: "ollama", FirewallLog: logs})

	if got := filepath.Dir(pl.RunLogDir); got != logs {
		t.Errorf("run log dir %q is not in --firewall-log %q", pl.RunLogDir, logs)
	}
	if _, err := os.Stat(filepath.Join(dataHome, "isolate", "firewall")); !errors.Is(err, iofs.ErrNotExist) {
		t.Errorf("default firewall log dir exists (err %v), want it unused", err)
	}
}
