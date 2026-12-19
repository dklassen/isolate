// Package realpath resolves user-given host paths to where they really are.
// Its Path can only be made by Resolve, so code that takes a Path cannot be
// handed one that skipped resolving.
package realpath

import (
	"errors"
	"fmt"
	iofs "io/fs"
	"os"
	"path/filepath"
)

var (
	// ErrEmpty is Resolve's error for "": it is not taken as the working dir.
	ErrEmpty = errors.New("empty path")
	// ErrMissing is the error for a path that does not exist: worded for
	// the user, and still fs.ErrNotExist to errors.Is.
	ErrMissing error = missingError{}
)

type missingError struct{}

func (missingError) Error() string        { return "does not exist; create it first" }
func (missingError) Is(target error) bool { return target == iofs.ErrNotExist }

// Path is where an existing path really is: absolute, with symlinks and ".."
// resolved as the kernel resolves them. Its field is unexported, so Resolve
// is the only way to make one; the zero Path is none.
type Path struct{ path string }

// Resolve returns the Path of an existing path; a missing path, or a
// dangling link, is an error wrapping ErrMissing.
func Resolve(path string) (Path, error) {
	if path == "" {
		return Path{}, ErrEmpty
	}
	full := path
	if !filepath.IsAbs(path) {
		wd, err := os.Getwd()
		if err != nil {
			return Path{}, fmt.Errorf("resolve %q: %w", path, err)
		}
		// Not filepath.Join or Abs: they collapse ".." before links are followed.
		full = wd + string(filepath.Separator) + path
	}
	resolved, err := filepath.EvalSymlinks(full)
	if errors.Is(err, iofs.ErrNotExist) {
		return Path{}, fmt.Errorf("%s %w", path, ErrMissing)
	}
	if err != nil {
		return Path{}, fmt.Errorf("resolve %q: %w", path, err)
	}
	return Path{resolved}, nil
}

// String is the resolved path.
func (p Path) String() string { return p.path }

// IsZero reports whether p is the zero Path, which names nothing.
func (p Path) IsZero() bool { return p.path == "" }

// Within reports whether p is dir or inside it. Dirs are compared by
// identity, not by name: on a case-insensitive volume (macOS's default)
// /a/B and /a/b are one dir, and /a/bc is never inside /a/b.
func (p Path) Within(dir Path) (bool, error) {
	target, err := os.Stat(dir.path)
	if err != nil {
		return false, fmt.Errorf("%w", err)
	}
	for q := p.path; ; q = filepath.Dir(q) {
		info, err := os.Stat(q)
		if err != nil {
			return false, fmt.Errorf("%w", err)
		}
		if os.SameFile(info, target) {
			return true, nil
		}
		if filepath.Dir(q) == q {
			return false, nil
		}
	}
}
