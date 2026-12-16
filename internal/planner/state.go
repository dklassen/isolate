package planner

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	iofs "io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dklassen/isolate/internal/agent"
	"github.com/dklassen/isolate/internal/container"
)

var (
	errUnknownTemplate = errors.New("is not a bundled template")
	errNoInstructions  = errors.New("has no instructions file")
)

// defaultTemplate is the bundled template a run uses when it names none.
const defaultTemplate = "default"

// Layout of the bundled templates FS handed to New.
const (
	// templatesDirFmt holds an agent's templates, one dir per template.
	templatesDirFmt = "agents/%s/templates"
	// initialTree is written into a store once, when it is created.
	initialTree = "initial"
	// managedTree is written over a store on every run.
	managedTree = "managed"
	// sharedSkills holds the skills every agent with a SkillsDir gets.
	sharedSkills = "shared/skills"
	// sharedInstructions is isolate's instructions file, one for every agent.
	sharedInstructions = "shared/AGENTS.md"
	// instructionsMarker in a template dir opts its stores into
	// sharedInstructions, written to the agent's InstructionsFile.
	instructionsMarker = "shared-instructions"
)

// folderPathFile names the file in a folder's store dir that records the
// folder's path, so a hashed key can be traced back and reattached.
const folderPathFile = "path"

// initialDoneSuffix names the marker beside a store recording that its
// initial files were all written. The name predates the initial/ dir and
// stays so existing stores are not written again.
const initialDoneSuffix = ".seeded"

// copyMode says what copyInto does with a file that already exists.
type copyMode int

const (
	// overwrite replaces it: managed files are isolate's.
	overwrite copyMode = iota
	// keepExisting leaves it: initial files are the agent's once written.
	keepExisting
)

// configMounts resolves every config-related mount in mount order: the config
// dir (an explicit --config, or else the folder's store), then what nests
// inside it (--config-file, --sessions, the per-folder projects dir). It
// returns the store dir, or "" when the config dir is not one.
func (p Planner) configMounts(ag *agent.Agent, req RunRequest, absTarget string) (string, []container.Mount, error) {
	tmpl, bundled, err := p.resolveTemplate(ag, req.Template)
	if err != nil {
		return "", nil, err
	}
	var configDir []container.Mount
	if req.Config != "" {
		mnt, err := configMount(ag, req.Config)
		if err != nil {
			return "", nil, err
		}
		configDir = []container.Mount{mnt}
	}
	nested, err := buildMounts(ag, req.ConfigFile, req.Sessions)
	if err != nil {
		return "", nil, err
	}
	// The store is written only once every flag above has checked out, and
	// only when no explicit config took the config dir: that one is the
	// user's, mounted as-is and never touched.
	var stateDir string
	if configDir == nil && bundled {
		if stateDir, err = p.agentState(ag, tmpl, absTarget); err != nil {
			return "", nil, err
		}
		configDir = []container.Mount{{Host: stateDir, Target: ag.ConfigDir}}
	}
	projects, err := projectsMount(ag, tmpl, absTarget, stateDir)
	if err != nil {
		return "", nil, err
	}
	return stateDir, slices.Concat(configDir, nested, projects), nil
}

// resolveTemplate returns the template a run of ag uses, and whether it is
// bundled. "" means defaultTemplate. An agent with no bundled templates at all
// always uses defaultTemplate: a profile's template names its own
// agent's flow, and --agent can override that agent. For an agent that has
// templates, a name it lacks is an error, even when an explicit config means the
// store won't be used, so a typo never passes silently.
func (p Planner) resolveTemplate(ag *agent.Agent, tmpl string) (name string, bundled bool, err error) {
	if tmpl == "" {
		tmpl = defaultTemplate
	}
	names, err := p.templateNames(ag)
	if err != nil || len(names) == 0 {
		return defaultTemplate, false, err
	}
	// An exact match against the template dirs, never a path lookup: the
	// name becomes a store path, and ".", ".." or "a/b" would point it at a
	// parent of other stores or another agent's template.
	bundled = slices.Contains(names, tmpl)
	if !bundled && tmpl != defaultTemplate {
		return "", false, fmt.Errorf("--profile: template %q %w for agent %q", tmpl, errUnknownTemplate, ag.Name)
	}
	return tmpl, bundled, nil
}

// templateNames lists ag's bundled templates: the dirs directly under its
// templates dir. None (nil) when it has no templates dir.
func (p Planner) templateNames(ag *agent.Agent) ([]string, error) {
	if p.templates == nil {
		return nil, nil
	}
	entries, err := iofs.ReadDir(p.templates, fmt.Sprintf(templatesDirFmt, ag.Name))
	if errors.Is(err, iofs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("agent state: %w", err)
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	return names, nil
}

// agentState returns absTarget's central config store for ag under the
// bundled template, creating it with the initial files on first use and syncing
// the isolate-owned files into it on every run.
func (p Planner) agentState(ag *agent.Agent, tmpl, absTarget string) (string, error) {
	tmplDir := path.Join(fmt.Sprintf(templatesDirFmt, ag.Name), tmpl)
	dir, err := storeDir(absTarget, ag.Name, tmpl)
	if err != nil {
		return "", err
	}
	if err := writeInitial(p.templates, path.Join(tmplDir, initialTree), dir); err != nil {
		return "", fmt.Errorf("agent state: initial files into %s: %w", dir, err)
	}
	if err := recordFolder(absTarget); err != nil {
		return "", err
	}
	if err := syncManaged(p.templates, tmplDir, ag, dir); err != nil {
		return "", fmt.Errorf("agent state: managed files into %s: %w", dir, err)
	}
	return dir, nil
}

// projectsMount gives an agent that keeps per-working-directory state inside
// its config dir (ag.ProjectsDir) a per-folder dir there, at the path it
// would have inside the folder's store. It applies with an explicit config
// too, which is otherwise one dir shared by every folder; the mount only
// covers that subdir and writes nothing into the config itself. A run whose
// config dir is already the folder's store needs no extra mount.
func projectsMount(ag *agent.Agent, tmpl, absTarget, stateDir string) ([]container.Mount, error) {
	if ag.ProjectsDir == "" || stateDir != "" {
		return nil, nil
	}
	rel, err := filepath.Rel(ag.ConfigDir, ag.ProjectsDir)
	if err != nil {
		return nil, fmt.Errorf("agent state: %w", err)
	}
	store, err := storeDir(absTarget, ag.Name, tmpl)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(store, rel)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("agent state: %w", err)
	}
	if err := recordFolder(absTarget); err != nil {
		return nil, err
	}
	return []container.Mount{{Host: dir, Target: ag.ProjectsDir}}, nil
}

// storeDir is the store for absTarget, agent and tmpl; it is not created.
func storeDir(absTarget, agentName, tmpl string) (string, error) {
	root, err := stateRoot()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(root, folderKey(absTarget), agentName, tmpl)
	if err := checkMountHostPath(dir); err != nil {
		return "", fmt.Errorf("agent state: %w", err)
	}
	return dir, nil
}

// recordFolder writes absTarget's path beside its stores, outside any mount.
func recordFolder(absTarget string) error {
	root, err := stateRoot()
	if err != nil {
		return err
	}
	project := filepath.Join(root, folderKey(absTarget))
	if err := os.MkdirAll(project, 0o700); err != nil {
		return fmt.Errorf("agent state: %w", err)
	}
	if err := os.WriteFile(filepath.Join(project, folderPathFile), []byte(absTarget+"\n"), 0o600); err != nil {
		return fmt.Errorf("agent state: %w", err)
	}
	return nil
}

// stateRoot is where folders' stores live, beside isolate's firewall logs.
func stateRoot() (string, error) {
	data := os.Getenv("XDG_DATA_HOME")
	if data == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("agent state: %w", err)
		}
		data = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(data, "isolate", "projects"), nil
}

// folderKey names a folder's store: its basename, for browsing, plus a
// digest of its resolved path, for uniqueness.
func folderKey(absTarget string) string {
	sum := sha256.Sum256([]byte(absTarget))
	return filepath.Base(absTarget) + "-" + hex.EncodeToString(sum[:8])
}

// writeInitial writes the src tree into dir, once. Completion is recorded in a
// marker beside dir, outside the mount the agent can change, and not
// inferred from dir existing: dir may already hold other state (claude's
// projects mount creates it). Until the marker is written, every run copies
// whatever initial files are still missing, keeping files already there, so an
// interrupted write is finished by the next run rather than skipped.
func writeInitial(templates iofs.FS, src, dir string) error {
	marker := filepath.Join(filepath.Dir(dir), "."+filepath.Base(dir)+initialDoneSuffix)
	if _, err := os.Stat(marker); err == nil {
		return nil
	} else if !errors.Is(err, iofs.ErrNotExist) {
		return fmt.Errorf("%w", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("%w", err)
	}
	if err := copyInto(templates, src, dir, ".", keepExisting); err != nil {
		return err
	}
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		return fmt.Errorf("%w", err)
	}
	return nil
}

// syncManaged writes tmplDir's managed tree over dir, then the shared
// instructions if the template opts in, and brings each shared skill under
// ag's skills dir up to date, leaving skills the agent created itself alone.
// Another run of the same folder may be reading the store meanwhile, so
// files are replaced one by one, atomically, and never removed first.
func syncManaged(templates iofs.FS, tmplDir string, ag *agent.Agent, dir string) error {
	if err := copyInto(templates, path.Join(tmplDir, managedTree), dir, ".", overwrite); err != nil {
		return err
	}
	if err := syncInstructions(templates, tmplDir, ag, dir); err != nil {
		return err
	}
	if ag.SkillsDir == "" {
		return nil
	}
	skillsDir, err := filepath.Rel(ag.ConfigDir, ag.SkillsDir)
	if err != nil {
		return fmt.Errorf("%w", err)
	}
	skills, err := iofs.ReadDir(templates, sharedSkills)
	if errors.Is(err, iofs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w", err)
	}
	for _, skill := range skills {
		if !skill.IsDir() {
			continue
		}
		skillSrc := path.Join(sharedSkills, skill.Name())
		dst := filepath.Join(skillsDir, skill.Name())
		if err := copyInto(templates, skillSrc, dir, dst, overwrite); err != nil {
			return err
		}
		if err := prune(templates, skillSrc, dir, dst); err != nil {
			return err
		}
	}
	return nil
}

// copyInto copies the files under src in fsys to dst inside the dir rootDir;
// a missing src copies nothing. Every write goes through an os.Root: the
// agent can change anything in its store, so a symlink it planted must never
// redirect isolate's writes onto the host. Whatever sits where a shipped dir
// or file belongs (a link, a file, a dir, a read-only file) is replaced, so
// nothing the agent does in its store can stop later runs; with
// keepExisting, an existing file is left as it is instead.
func copyInto(fsys iofs.FS, src, rootDir, dst string, mode copyMode) error {
	if _, err := iofs.Stat(fsys, src); errors.Is(err, iofs.ErrNotExist) {
		return nil
	}
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		return fmt.Errorf("%w", err)
	}
	defer root.Close()

	// dst's own ancestors aren't walked below, so they're checked here.
	if err := ensureAncestors(root, dst); err != nil {
		return err
	}
	err = iofs.WalkDir(fsys, src, func(p string, d iofs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := filepath.Join(dst, filepath.FromSlash(strings.TrimPrefix(p, src)))
		if d.IsDir() {
			return ensureDir(root, name)
		}
		if mode == keepExisting {
			if _, err := root.Lstat(name); err == nil {
				return nil
			}
		}
		data, err := iofs.ReadFile(fsys, p)
		if err != nil {
			return fmt.Errorf("%w", err)
		}
		return replaceFile(root, name, data)
	})
	if err != nil {
		return fmt.Errorf("%w", err)
	}
	return nil
}

// ensureAncestors makes every parent dir of name a real dir.
func ensureAncestors(root *os.Root, name string) error {
	var ancestors []string
	for anc := filepath.Dir(name); anc != "." && anc != string(filepath.Separator); anc = filepath.Dir(anc) {
		ancestors = append(ancestors, anc)
	}
	for _, anc := range slices.Backward(ancestors) {
		if err := ensureDir(root, anc); err != nil {
			return err
		}
	}
	return nil
}

// ensureDir makes name a real, writable dir, replacing a file or link there.
func ensureDir(root *os.Root, name string) error {
	if info, err := root.Lstat(name); err == nil && !info.IsDir() {
		if err := root.RemoveAll(name); err != nil {
			return fmt.Errorf("%w", err)
		}
	}
	if err := root.MkdirAll(name, 0o700); err != nil {
		return fmt.Errorf("%w", err)
	}
	if err := root.Chmod(name, 0o700); err != nil {
		return fmt.Errorf("%w", err)
	}
	return nil
}

// replaceFile atomically replaces name with data: a reader sees the old file
// or the new one, never a partial write. Renaming replaces a link or a
// read-only file in place; a dir in the way is removed first.
func replaceFile(root *os.Root, name string, data []byte) error {
	if info, err := root.Lstat(name); err == nil && info.IsDir() {
		if err := root.RemoveAll(name); err != nil {
			return fmt.Errorf("%w", err)
		}
	}
	suffix := make([]byte, 6)
	if _, err := rand.Read(suffix); err != nil {
		return fmt.Errorf("%w", err)
	}
	tmp := name + ".isolate-" + hex.EncodeToString(suffix)
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("%w", err)
	}
	_, werr := f.Write(data)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = root.Rename(tmp, name)
	}
	if werr != nil {
		// tmp is ours alone; failing to remove it leaves only an unused file.
		_ = root.Remove(tmp)
		return fmt.Errorf("%w", werr)
	}
	return nil
}

// prune removes everything under dst inside rootDir that src in fsys does
// not ship, so a file dropped from a shipped skill doesn't linger.
func prune(fsys iofs.FS, src, rootDir, dst string) error {
	shipped := map[string]bool{}
	err := iofs.WalkDir(fsys, src, func(p string, _ iofs.DirEntry, err error) error {
		shipped[strings.TrimPrefix(strings.TrimPrefix(p, src), "/")] = true
		return err
	})
	if err != nil {
		return fmt.Errorf("%w", err)
	}
	// Opened through the store's own root, not by host path: the agent may
	// swap dst for a link at any moment, and that must not move the prune.
	storeRoot, err := os.OpenRoot(rootDir)
	if err != nil {
		return fmt.Errorf("%w", err)
	}
	defer storeRoot.Close()
	root, err := storeRoot.OpenRoot(dst)
	if err != nil {
		return fmt.Errorf("%w", err)
	}
	defer root.Close()

	var stale []string
	err = iofs.WalkDir(root.FS(), ".", func(p string, d iofs.DirEntry, err error) error {
		if err != nil || p == "." {
			return err
		}
		if shipped[p] {
			return nil
		}
		stale = append(stale, p)
		if d.IsDir() {
			return iofs.SkipDir
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("%w", err)
	}
	for _, p := range stale {
		if err := root.RemoveAll(filepath.FromSlash(p)); err != nil {
			return fmt.Errorf("%w", err)
		}
	}
	return nil
}

// syncInstructions writes sharedInstructions to ag's InstructionsFile in dir
// when tmplDir carries instructionsMarker. A file already there that isn't a
// copy of them (pi's old per-folder memory, kept at the same path) is moved
// to <name>.old first, once, rather than overwritten.
func syncInstructions(templates iofs.FS, tmplDir string, ag *agent.Agent, dir string) error {
	if _, err := iofs.Stat(templates, path.Join(tmplDir, instructionsMarker)); errors.Is(err, iofs.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("%w", err)
	}
	if ag.InstructionsFile == "" {
		return fmt.Errorf("%s asks for shared instructions, but agent %q %w", tmplDir, ag.Name, errNoInstructions)
	}
	name, err := filepath.Rel(ag.ConfigDir, ag.InstructionsFile)
	if err != nil {
		return fmt.Errorf("%w", err)
	}
	shipped, err := iofs.ReadFile(templates, sharedInstructions)
	if err != nil {
		return fmt.Errorf("%w", err)
	}
	if err := setAsideForeign(dir, name, shipped); err != nil {
		return err
	}
	return copyInto(templates, sharedInstructions, dir, name, overwrite)
}

// setAsideForeign renames name in rootDir to name+".old" when it is a regular
// file whose first line differs from shipped's and no .old file exists yet:
// it was not written by isolate, so it may hold the agent's own notes.
func setAsideForeign(rootDir, name string, shipped []byte) error {
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		return fmt.Errorf("%w", err)
	}
	defer root.Close()
	if info, err := root.Lstat(name); err != nil || !info.Mode().IsRegular() {
		return nil // missing, or something replaceFile clears anyway
	}
	if _, err := root.Lstat(name + ".old"); err == nil {
		return nil
	}
	existing, err := root.ReadFile(name)
	if err != nil {
		return fmt.Errorf("%w", err)
	}
	firstLine := func(b []byte) []byte { line, _, _ := bytes.Cut(b, []byte("\n")); return line }
	if bytes.Equal(firstLine(existing), firstLine(shipped)) {
		return nil
	}
	if err := root.Rename(name, name+".old"); err != nil {
		return fmt.Errorf("%w", err)
	}
	return nil
}
