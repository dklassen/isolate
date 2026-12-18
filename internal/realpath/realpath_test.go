package realpath_test

import (
	"errors"
	iofs "io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dklassen/isolate/internal/realpath"
)

func mustResolve(t *testing.T, path string) realpath.Path {
	t.Helper()
	p, err := realpath.Resolve(path)
	if err != nil {
		t.Fatalf("realpath.Resolve(%s): %v", path, err)
	}
	return p
}

func mkdirs(t *testing.T, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatal(err)
		}
	}
}

// rawPath joins elems with the separator but, unlike filepath.Join, does not
// collapse "..": the input a user could type.
func rawPath(elems ...string) string {
	return strings.Join(elems, string(filepath.Separator))
}

func TestResolvePathFollowsLinks(t *testing.T) {
	target := mustResolve(t, t.TempDir())
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(target.String(), link); err != nil {
		t.Fatal(err)
	}

	if got := mustResolve(t, link); got != target {
		t.Errorf("Resolve = %s, want %s", got, target)
	}
}

// root/link -> root/x/y, so link/.. is root/x as the kernel sees it, while
// lexically it is root.
func dotDotLayout(t *testing.T) (root string) {
	t.Helper()
	root = mustResolve(t, t.TempDir()).String()
	mkdirs(t, filepath.Join(root, "x", "y"), filepath.Join(root, "x", "b"), filepath.Join(root, "b"))
	if err := os.Symlink(filepath.Join(root, "x", "y"), filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestResolvePathTakesDotDotFromWhereTheLinkLeads(t *testing.T) {
	root := dotDotLayout(t)

	got := mustResolve(t, rawPath(root, "link", "..", "b"))

	if want := filepath.Join(root, "x", "b"); got.String() != want {
		t.Errorf("realpath.Resolve(link/../b) = %s, want %s, not the lexical %s", got, want, filepath.Join(root, "b"))
	}
}

func TestResolvePathTakesDotDotFromWhereTheLinkLeadsInARelativePath(t *testing.T) {
	root := dotDotLayout(t)
	t.Chdir(root)

	got := mustResolve(t, rawPath("link", "..", "b"))

	if want := filepath.Join(root, "x", "b"); got.String() != want {
		t.Errorf("realpath.Resolve(link/../b) = %s, want %s, not the lexical %s", got, want, filepath.Join(root, "b"))
	}
}

func TestResolvePathRefusesMissingPaths(t *testing.T) {
	for name, setup := range map[string]func(t *testing.T, dir string) string{
		"missing path": func(t *testing.T, dir string) string {
			t.Helper()
			return filepath.Join(dir, "missing")
		},
		"missing tail under a link": func(t *testing.T, dir string) string {
			t.Helper()
			link := filepath.Join(dir, "link")
			if err := os.Symlink(dir, link); err != nil {
				t.Fatal(err)
			}
			return filepath.Join(link, "missing")
		},
		"dangling link": func(t *testing.T, dir string) string {
			t.Helper()
			link := filepath.Join(dir, "dangling")
			if err := os.Symlink(filepath.Join(dir, "missing"), link); err != nil {
				t.Fatal(err)
			}
			return link
		},
	} {
		t.Run(name, func(t *testing.T) {
			path := setup(t, t.TempDir())

			if got, err := realpath.Resolve(path); !errors.Is(err, iofs.ErrNotExist) {
				t.Errorf("realpath.Resolve(%s) = %s, %v; want an error wrapping %v", path, got, err, iofs.ErrNotExist)
			}
		})
	}
}

func TestResolvePathMakesRelativePathAbsolute(t *testing.T) {
	t.Chdir(t.TempDir())
	mkdirs(t, "rel")

	if got := mustResolve(t, "rel"); !filepath.IsAbs(got.String()) {
		t.Errorf("realpath.Resolve(rel) = %s, want an absolute path", got)
	}
}

func TestResolvePathRejectsEmptyPath(t *testing.T) {
	if _, err := realpath.Resolve(""); !errors.Is(err, realpath.ErrEmpty) {
		t.Errorf(`realpath.Resolve("") err = %v, want %v`, err, realpath.ErrEmpty)
	}
}

func TestResolvePathFailsClosedOnLinkLoop(t *testing.T) {
	for name, links := range map[string]map[string]string{
		"self":            {"a": "a"},
		"pair":            {"a": "b", "b": "a"},
		"relative pair":   {"a": "./b", "b": "./a"},
		"loop under tail": {"a": "b/sub", "b": "a"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			for link, target := range links {
				if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
					t.Fatal(err)
				}
			}

			if got, err := realpath.Resolve(filepath.Join(dir, "a")); err == nil {
				t.Errorf("realpath.Resolve(loop) = %s, want an error", got)
			}
		})
	}
}

func mustWithin(t *testing.T, p, dir realpath.Path) bool {
	t.Helper()
	in, err := p.Within(dir)
	if err != nil {
		t.Fatalf("%s.Within(%s): %v", p, dir, err)
	}
	return in
}

func TestWithinSeesThroughLinkToAncestor(t *testing.T) {
	home := t.TempDir()
	state := filepath.Join(home, "share", "isolate")
	mkdirs(t, state)
	link := filepath.Join(t.TempDir(), "home")
	if err := os.Symlink(home, link); err != nil {
		t.Fatal(err)
	}

	if !mustWithin(t, mustResolve(t, state), mustResolve(t, link)) {
		t.Errorf("%s not within %s (-> %s), want it within", state, link, home)
	}
}

func TestWithinIsOneWay(t *testing.T) {
	outer := mustResolve(t, t.TempDir())
	mkdirs(t, filepath.Join(outer.String(), "a", "b"))
	inner := mustResolve(t, filepath.Join(outer.String(), "a", "b"))

	if !mustWithin(t, inner, outer) || mustWithin(t, outer, inner) {
		t.Errorf("want %s within %s and not the reverse", inner, outer)
	}
}

func TestWithinIncludesTheDirItself(t *testing.T) {
	dir := mustResolve(t, t.TempDir())

	if !mustWithin(t, dir, dir) {
		t.Errorf("%s not within itself", dir)
	}
}

func TestWithinComparesDirsNotNames(t *testing.T) {
	dir := mustResolve(t, t.TempDir()).String()
	mkdirs(t, filepath.Join(dir, "isolate"), filepath.Join(dir, "isolate-old"))
	state := mustResolve(t, filepath.Join(dir, "isolate"))
	sibling := mustResolve(t, filepath.Join(dir, "isolate-old"))

	if mustWithin(t, sibling, state) {
		t.Errorf("%s within %s, want a sibling sharing a prefix outside it", sibling, state)
	}
}

func TestWithinFailsClosedWhenDirIsGone(t *testing.T) {
	dir := mustResolve(t, t.TempDir())
	mkdirs(t, filepath.Join(dir.String(), "gone"))
	gone := mustResolve(t, filepath.Join(dir.String(), "gone"))
	if err := os.Remove(gone.String()); err != nil {
		t.Fatal(err)
	}

	if _, err := dir.Within(gone); err == nil {
		t.Error("within(missing dir) succeeded, want an error")
	}
}
