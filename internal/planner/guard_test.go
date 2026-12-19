package planner_test

import (
	"errors"
	iofs "io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dklassen/isolate/internal/planner"
)

// A run mounts its folder read-write, so the folder must not hold isolate's
// own state: every folder's store (logins, transcripts, memory) lives under
// $XDG_DATA_HOME/isolate, and a folder that contains it, or sits inside it,
// would hand all of that to the agent.
func TestPlanRefusesFolderOverlappingIsolateState(t *testing.T) {
	for name, folderOf := range map[string]func(dataHome string) string{
		"ancestor of the data dir": filepath.Dir,
		"the data dir itself":      func(d string) string { return d },
		"isolate's dir":            func(d string) string { return filepath.Join(d, "isolate") },
		"inside a store":           func(d string) string { return filepath.Join(d, "isolate", "projects", "x-0123", "pi", "default") },
	} {
		t.Run(name, func(t *testing.T) {
			dataHome := filepath.Join(t.TempDir(), "share")
			t.Setenv("XDG_DATA_HOME", dataHome)
			folder := mkdir(t, folderOf(dataHome))

			_, err := planWith(t, stateAssets(), planner.RunRequest{Folder: folder})

			assertRefusedOverlap(t, err, dataHome)
		})
	}
}

// Before the first run there is no data dir yet; the run creates it, inside
// the folder: still refused, and no store is created.
func TestPlanRefusesAncestorOfIsolateDataDirBeforeItExists(t *testing.T) {
	dataHome := filepath.Join(t.TempDir(), "share")
	t.Setenv("XDG_DATA_HOME", dataHome)

	_, err := planWith(t, stateAssets(), planner.RunRequest{Folder: filepath.Dir(dataHome)})

	assertRefusedOverlap(t, err, dataHome)
	if stores := filepath.Join(dataHome, "isolate", "projects"); exists(stores) {
		t.Errorf("%s exists, want no store created", stores)
	}
}

// A dangling link at (or above) the data dir leads to no dir that can be
// checked: the run is refused and nothing is created where it points.
func TestPlanRefusesDanglingLinkAsIsolateDataDir(t *testing.T) {
	for name, linkAt := range map[string]func(dataHome string) string{
		"the data dir":    func(d string) string { return filepath.Join(d, "isolate") },
		"an ancestor dir": func(d string) string { return d },
	} {
		t.Run(name, func(t *testing.T) {
			root := realTempDir(t)
			folder := mkdir(t, filepath.Join(root, "proj"))
			target := filepath.Join(folder, ".isolate")
			dataHome := filepath.Join(root, "share")
			link := linkAt(dataHome)
			mkdir(t, filepath.Dir(link))
			symlink(t, target, link)
			t.Setenv("XDG_DATA_HOME", dataHome)

			_, err := planWith(t, stateAssets(), planner.RunRequest{Folder: folder})

			if err == nil || !strings.Contains(err.Error(), link) {
				t.Errorf("Plan err = %v, want it refused, naming %s", err, link)
			}
			if exists(target) {
				t.Errorf("%s exists, want nothing created through the link", target)
			}
		})
	}
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return !errors.Is(err, iofs.ErrNotExist)
}

func TestPlanAllowsFolderBesideIsolateState(t *testing.T) {
	dataHome := t.TempDir()
	t.Setenv("XDG_DATA_HOME", dataHome)
	for _, folder := range []string{
		filepath.Join(dataHome, "isolate-old"), // shares a prefix, not a path component
		filepath.Join(dataHome, "other"),
	} {
		if _, err := planWith(t, stateAssets(), planner.RunRequest{Folder: mkdir(t, folder)}); err != nil {
			t.Errorf("Plan(%s): %v, want it allowed", folder, err)
		}
	}
}

func TestPlanRefusesFolderThatIsAFile(t *testing.T) {
	_, dir := stateEnv(t)
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := planWith(t, stateAssets(), planner.RunRequest{Folder: file})

	if err == nil || !strings.Contains(err.Error(), "is not a directory") {
		t.Errorf("Plan err = %v, want it to say the folder is not a directory", err)
	}
}

func assertRefusedOverlap(t *testing.T, err error, dataHome string) {
	t.Helper()
	if err == nil {
		t.Fatal("Plan succeeded, want it to refuse the folder")
	}
	if want := "overlaps isolate's own state"; !strings.Contains(err.Error(), want) {
		t.Errorf("Plan err = %v, want it to say it %s", err, want)
	}
	if dir := filepath.Join(dataHome, "isolate"); !strings.Contains(err.Error(), dir) {
		t.Errorf("Plan err = %v, want it to name isolate's dir %s", err, dir)
	}
}

// symlinkCase lays out a scenario under root (a symlink-free temp dir) and
// returns the XDG_DATA_HOME to use and the <folder> to plan.
type symlinkCase struct {
	setup func(t *testing.T, root string) (dataHome, folder string)
	want  outcome
}

type outcome int

const (
	refused outcome = iota // Plan names isolate's dir as the overlap
	missing                // Plan says the folder does not exist, and creates nothing there
	fails                  // Plan errors for another reason
	allowed
)

func mkdir(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(path, 0o750); err != nil {
		t.Fatal(err)
	}
	return path
}

func symlink(t *testing.T, target, link string) string {
	t.Helper()
	mkdir(t, filepath.Dir(link))
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	return link
}

// rawPath joins elems with the separator but, unlike filepath.Join, does not
// collapse "..": the input a user could type.
func rawPath(elems ...string) string {
	return strings.Join(elems, string(filepath.Separator))
}

func TestPlanSeesThroughSymlinks(t *testing.T) {
	share := func(root string) string { return filepath.Join(root, "share") }
	state := func(root string) string { return filepath.Join(root, "share", "isolate") }

	for name, tc := range map[string]symlinkCase{
		"link to an ancestor of the data dir": {want: refused, setup: func(t *testing.T, root string) (string, string) {
			t.Helper()
			return share(root), symlink(t, root, filepath.Join(root, "w", "home"))
		}},
		"link to isolate's dir": {want: refused, setup: func(t *testing.T, root string) (string, string) {
			t.Helper()
			return share(root), symlink(t, mkdir(t, state(root)), filepath.Join(root, "w", "s"))
		}},
		"link into an existing store": {want: refused, setup: func(t *testing.T, root string) (string, string) {
			t.Helper()
			store := mkdir(t, filepath.Join(state(root), "projects", "x-0123"))
			return share(root), symlink(t, store, filepath.Join(root, "w", "s"))
		}},
		"chain of links": {want: refused, setup: func(t *testing.T, root string) (string, string) {
			t.Helper()
			mid := symlink(t, root, filepath.Join(root, "w", "mid"))
			return share(root), symlink(t, mid, filepath.Join(root, "w", "outer"))
		}},
		"relative link target": {want: refused, setup: func(t *testing.T, root string) (string, string) {
			t.Helper()
			mkdir(t, share(root))
			return share(root), symlink(t, filepath.Join("..", "share"), filepath.Join(root, "w", "rel"))
		}},
		"dot-dot after a link that leads into isolate's dir": {want: refused, setup: func(t *testing.T, root string) (string, string) {
			t.Helper()
			store := mkdir(t, filepath.Join(state(root), "projects", "x-0123"))
			symlink(t, store, filepath.Join(root, "w", "l"))
			return share(root), rawPath(root, "w", "l", "..")
		}},
		"data dir behind a link, folder is its real ancestor": {want: refused, setup: func(t *testing.T, root string) (string, string) {
			t.Helper()
			realShare := mkdir(t, filepath.Join(root, "real-share"))
			return symlink(t, realShare, filepath.Join(root, "share-link")), realShare
		}},
		"data dir behind a link, folder inside its real path": {want: refused, setup: func(t *testing.T, root string) (string, string) {
			t.Helper()
			realShare := mkdir(t, filepath.Join(root, "real-share"))
			dataHome := symlink(t, realShare, filepath.Join(root, "share-link"))
			return dataHome, mkdir(t, filepath.Join(realShare, "isolate", "projects", "x-0123"))
		}},
		"missing folder": {want: missing, setup: func(t *testing.T, root string) (string, string) {
			t.Helper()
			return share(root), filepath.Join(root, "new")
		}},
		"missing tail under a link to an ancestor": {want: missing, setup: func(t *testing.T, root string) (string, string) {
			t.Helper()
			link := symlink(t, root, filepath.Join(root, "w", "home"))
			return share(root), filepath.Join(link, "share", "isolate", "projects", "new")
		}},
		"dangling link into isolate's dir": {want: missing, setup: func(t *testing.T, root string) (string, string) {
			t.Helper()
			mkdir(t, filepath.Join(state(root), "projects"))
			target := filepath.Join(state(root), "projects", "new")
			return share(root), symlink(t, target, filepath.Join(root, "w", "dangling"))
		}},
		"missing tail under a dangling link into isolate's dir": {want: missing, setup: func(t *testing.T, root string) (string, string) {
			t.Helper()
			mkdir(t, state(root))
			link := symlink(t, filepath.Join(state(root), "gone"), filepath.Join(root, "w", "dangling"))
			return share(root), filepath.Join(link, "sub")
		}},
		"relative dangling link under a linked parent into isolate's dir": {want: missing, setup: func(t *testing.T, root string) (string, string) {
			t.Helper()
			projects := mkdir(t, filepath.Join(state(root), "projects"))
			symlink(t, filepath.Join("..", "new"), filepath.Join(projects, "d"))
			return share(root), filepath.Join(symlink(t, projects, filepath.Join(root, "w", "p")), "d")
		}},
		"link loop": {want: fails, setup: func(t *testing.T, root string) (string, string) {
			t.Helper()
			a, b := filepath.Join(root, "w", "a"), filepath.Join(root, "w", "b")
			symlink(t, b, a)
			symlink(t, a, b)
			return share(root), a
		}},
		"link to a sibling sharing isolate's prefix": {want: allowed, setup: func(t *testing.T, root string) (string, string) {
			t.Helper()
			old := mkdir(t, filepath.Join(share(root), "isolate-old"))
			return share(root), symlink(t, old, filepath.Join(root, "w", "old"))
		}},
		"dot-dot after a link that leads out of isolate's dir": {want: allowed, setup: func(t *testing.T, root string) (string, string) {
			t.Helper()
			elsewhere := mkdir(t, filepath.Join(root, "elsewhere", "x"))
			symlink(t, elsewhere, filepath.Join(state(root), "l"))
			return share(root), rawPath(state(root), "l", "..")
		}},
		// The container resolves links inside the mount against its own
		// filesystem, so a link in the folder cannot reach the host's state.
		"folder containing a link to isolate's dir": {want: allowed, setup: func(t *testing.T, root string) (string, string) {
			t.Helper()
			proj := mkdir(t, filepath.Join(root, "proj"))
			symlink(t, mkdir(t, state(root)), filepath.Join(proj, "state"))
			return share(root), proj
		}},
	} {
		t.Run(name, func(t *testing.T) {
			dataHome, folder := tc.setup(t, realTempDir(t))
			t.Setenv("XDG_DATA_HOME", dataHome)

			_, err := planWith(t, stateAssets(), planner.RunRequest{Folder: folder})

			tc.want.check(t, err, dataHome, folder)
		})
	}
}

func (o outcome) check(t *testing.T, err error, dataHome, folder string) {
	t.Helper()
	switch o {
	case refused:
		assertRefusedOverlap(t, err, dataHome)
	case missing:
		if err == nil || !strings.Contains(err.Error(), "does not exist") {
			t.Errorf("Plan err = %v, want it to say the folder does not exist", err)
		}
		if _, err := os.Stat(folder); !errors.Is(err, iofs.ErrNotExist) {
			t.Errorf("Stat(%s) err = %v, want the folder not created", folder, err)
		}
	case fails:
		if err == nil {
			t.Fatal("Plan succeeded, want an error")
		}
	case allowed:
		if err != nil {
			t.Errorf("Plan(%s): %v, want it allowed", folder, err)
		}
	}
}

// Every user-chosen host path a run mounts is held to the same rule as the
// folder, not only <folder>.
func TestPlanRefusesMountFlagsOverlappingIsolateState(t *testing.T) {
	for name, tc := range map[string]struct {
		flag string
		req  func(t *testing.T, dataHome string) planner.RunRequest
	}{
		"--config at isolate's dir": {"--config", func(t *testing.T, d string) planner.RunRequest {
			t.Helper()
			return planner.RunRequest{Agent: "pi", Config: mkdir(t, filepath.Join(d, "isolate"))}
		}},
		"--config at an ancestor of the data dir": {"--config", func(t *testing.T, d string) planner.RunRequest {
			t.Helper()
			mkdir(t, filepath.Join(d, "isolate"))
			return planner.RunRequest{Agent: "pi", Config: d}
		}},
		"--sessions inside a store": {"--sessions", func(t *testing.T, d string) planner.RunRequest {
			t.Helper()
			return planner.RunRequest{Agent: "pi", Sessions: mkdir(t, filepath.Join(d, "isolate", "projects", "x-0123", "pi", "default", "sessions"))}
		}},
		"--sessions through a link to an ancestor": {"--sessions", func(t *testing.T, d string) planner.RunRequest {
			t.Helper()
			mkdir(t, filepath.Join(d, "isolate"))
			return planner.RunRequest{Agent: "pi", Sessions: symlink(t, d, filepath.Join(t.TempDir(), "s"))}
		}},
		"--config-file inside a store": {"--config-file", func(t *testing.T, d string) planner.RunRequest {
			t.Helper()
			store := mkdir(t, filepath.Join(d, "isolate", "projects", "x-0123", "claude", "default"))
			file := filepath.Join(store, ".claude.json")
			if err := os.WriteFile(file, []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
			return planner.RunRequest{Agent: "claude", Network: "open", ConfigFile: file}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			dataHome, folder := stateEnv(t)
			req := tc.req(t, dataHome)
			req.Folder = folder

			_, err := planWith(t, stateAssets(), req)

			assertRefusedOverlap(t, err, dataHome)
			if !strings.Contains(err.Error(), tc.flag) {
				t.Errorf("Plan err = %v, want it to name %s", err, tc.flag)
			}
		})
	}
}

// On a case-insensitive volume (macOS's default) one dir has many spellings;
// the guard compares dirs, not spellings.
func TestPlanRefusesIsolateStateSpelledInAnotherCase(t *testing.T) {
	for name, folderOf := range map[string]func(dataHome string) string{
		"isolate's dir": func(d string) string { return filepath.Join(d, "ISOLATE") },
		"an ancestor":   func(d string) string { return filepath.Join(filepath.Dir(d), "SHARE") },
	} {
		t.Run(name, func(t *testing.T) {
			dataHome := filepath.Join(t.TempDir(), "share")
			mkdir(t, filepath.Join(dataHome, "isolate"))
			if _, err := os.Stat(filepath.Join(dataHome, "ISOLATE")); err != nil {
				t.Skip("case-sensitive volume: no dir here has a second spelling")
			}
			t.Setenv("XDG_DATA_HOME", dataHome)

			_, err := planWith(t, stateAssets(), planner.RunRequest{Folder: folderOf(dataHome)})

			assertRefusedOverlap(t, err, dataHome)
		})
	}
}

// The XDG spec says a relative XDG_DATA_HOME is invalid and must be ignored;
// taking it from the cwd would move every store with the cwd.
func TestPlanIgnoresRelativeXDGDataHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", "share")
	t.Chdir(t.TempDir())
	folder := mkdir(t, filepath.Join(t.TempDir(), "folder"))

	planned := mustPlan(t, stateAssets(), planner.RunRequest{Folder: folder})

	if want := filepath.Join(home, ".local", "share", "isolate") + string(filepath.Separator); !strings.HasPrefix(planned.StateDir, want) {
		t.Errorf("StateDir = %s, want it under %s", planned.StateDir, want)
	}
}

// realTempDir is t.TempDir() with symlinks resolved (on macOS it sits under
// /var -> /private/var), as user-chosen paths are mounted resolved.
func realTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// Every user-given path is resolved the same way, so "link/.." is taken from
// where the link leads, as the kernel takes it, for --secrets-file and
// --firewall-log too.
func TestPlanResolvesSecretsFileAndFirewallLogThroughLinks(t *testing.T) {
	_, folder := stateEnv(t)
	root := realTempDir(t)
	mkdir(t, filepath.Join(root, "x", "y"))
	linked := mkdir(t, filepath.Join(root, "x", "b"))
	mkdir(t, filepath.Join(root, "b")) // the lexical reading of link/../b
	symlink(t, filepath.Join(root, "x", "y"), filepath.Join(root, "link"))
	writeFile(t, filepath.Join(linked, "secrets.env"), "K=v\n")
	writeFile(t, filepath.Join(root, "b", "secrets.env"), "K=lexical\n")

	pl := mustPlan(t, stateAssets(), planner.RunRequest{
		Folder:       folder,
		SecretsFiles: []string{rawPath(root, "link", "..", "b", "secrets.env")},
		FirewallLog:  rawPath(root, "link", "..", "b"),
	})

	if want := []string{filepath.Join(linked, "secrets.env")}; !slices.Equal(pl.Spec.EnvFiles, want) {
		t.Errorf("env files = %v, want %v", pl.Spec.EnvFiles, want)
	}
	if got := filepath.Dir(pl.RunLogDir); got != linked {
		t.Errorf("run log dir is under %s, want %s", got, linked)
	}
}
