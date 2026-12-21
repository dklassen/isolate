package planner

import (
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
	"github.com/dklassen/isolate/internal/network"
	"github.com/dklassen/isolate/internal/realpath"
)

var (
	errUnknownProfile = errors.New("is not a profile of agent")
	errNoInstructions = errors.New("has no instructions file")
)

// defaultProfile is the profile a run uses when it names none.
const defaultProfile = "default"

// Layout of the assets FS handed to New.
const (
	// profilesDirFmt holds the files of an agent's profiles, one dir per
	// profile.
	profilesDirFmt = "agents/%s/profiles"
	// initialTree is written into a store once, when it is created.
	initialTree = "initial"
	// managedTree is written over a store on every run.
	managedTree = "managed"
	// sharedSkills holds the skills every agent with a SkillsDir gets.
	sharedSkills = "shared/skills"
	// sharedInstructions is isolate's instructions file, one for every agent.
	sharedInstructions = "shared/AGENTS.md"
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

// configMounts resolves every config-related mount in mount order: the
// folder's store as the config dir, then the per-folder projects dir nested
// in it. It returns the store dir, or "" when the profile ships no files to
// build one from (hasFiles false); Plan refuses that for a profile that
// resolves models, whose catalog must be written into the store. No flag
// mounts another config dir.
func (p Planner) configMounts(ag *agent.Harness, prof profile, hasFiles bool, absTarget realpath.Path) (string, []container.Mount, error) {
	var (
		stateDir  string
		configDir []container.Mount
		err       error
	)
	if hasFiles {
		if stateDir, err = p.agentState(ag, prof, absTarget); err != nil {
			return "", nil, err
		}
		configDir = []container.Mount{{Host: stateDir, Target: ag.ConfigDir}}
	}
	projects, err := projectsMount(ag, prof.name, absTarget, stateDir)
	if err != nil {
		return "", nil, err
	}
	return stateDir, slices.Concat(configDir, projects), nil
}

// profile is the agent profile a run uses: its name, which keys its store,
// and its settings.
type profile struct {
	name string
	agent.Profile
}

// resolveProfile returns ag's profile called name; "" means defaultProfile.
// The name is looked up exactly, never as a path: it becomes a store path, and
// ".", ".." or "a/b" would point it at a parent of other stores or at another
// agent's profile. An unknown name is an error, so a typo never passes
// silently.
func resolveProfile(ag *agent.Harness, name string) (profile, error) {
	if name == "" {
		name = defaultProfile
	}
	settings, ok := ag.Profiles[name]
	if !ok {
		return profile{}, fmt.Errorf("--profile: %q %w %q", name, errUnknownProfile, ag.Name)
	}
	return profile{name: name, Profile: settings}, nil
}

// apply fills req's network from the profile where the command line left it
// unset. The model is settled by resolveModels.
func (prof profile) apply(req *RunRequest) {
	if !req.Set.Network && prof.Network() != (network.Mode{}) {
		req.Network = prof.Network().String()
	}
}

// storeFiles reports whether ag's profile ships files to build its store
// from, refusing a profile that resolves models but ships none: its catalog
// is written into the store, and without one the agent could run any model.
// This is the early refusal, before Ollama is asked; runModels.write
// enforces the same invariant at the point of writing.
func (p Planner) storeFiles(ag *agent.Harness, prof profile) (bool, error) {
	hasFiles, err := p.hasFiles(ag, prof)
	if err != nil {
		return false, err
	}
	if prof.ResolvesModels() && !hasFiles {
		return false, fmt.Errorf("--profile %q %w", prof.name, errNoStore)
	}
	return hasFiles, nil
}

// hasFiles reports whether the assets hold files for ag's profile: only then
// is a store built from them.
func (p Planner) hasFiles(ag *agent.Harness, prof profile) (bool, error) {
	if p.assets == nil {
		return false, nil
	}
	_, err := iofs.Stat(p.assets, path.Join(fmt.Sprintf(profilesDirFmt, ag.Name), prof.name))
	if errors.Is(err, iofs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("agent state: %w", err)
	}
	return true, nil
}

// agentState returns absTarget's central config store for ag under the
// profile, creating it with the initial files on first use and syncing
// the isolate-owned files into it on every run.
func (p Planner) agentState(ag *agent.Harness, prof profile, absTarget realpath.Path) (string, error) {
	profDir := path.Join(fmt.Sprintf(profilesDirFmt, ag.Name), prof.name)
	dir, err := storeDir(absTarget, ag.Name, prof.name)
	if err != nil {
		return "", err
	}
	if err := writeInitial(p.assets, path.Join(profDir, initialTree), dir); err != nil {
		return "", fmt.Errorf("agent state: initial files into %s: %w", dir, err)
	}
	if err := recordFolder(absTarget); err != nil {
		return "", err
	}
	if err := syncManaged(p.assets, profDir, prof.SharedInstructions(), ag, dir); err != nil {
		return "", fmt.Errorf("agent state: managed files into %s: %w", dir, err)
	}
	return dir, nil
}

// projectsMount gives an agent that keeps per-working-directory state inside
// its config dir (ag.ProjectsDir) a per-folder dir there, at the path it
// would have inside the folder's store, when the profile ships no files and
// so the config dir is not a store. A run whose config dir is already the
// folder's store needs no extra mount.
func projectsMount(ag *agent.Harness, profileName string, absTarget realpath.Path, stateDir string) ([]container.Mount, error) {
	if ag.ProjectsDir == "" || stateDir != "" {
		return nil, nil
	}
	rel, err := filepath.Rel(ag.ConfigDir, ag.ProjectsDir)
	if err != nil {
		return nil, fmt.Errorf("agent state: %w", err)
	}
	store, err := storeDir(absTarget, ag.Name, profileName)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(store, rel)
	if err := makeStoreDir(dir); err != nil {
		return nil, fmt.Errorf("agent state: %w", err)
	}
	if err := recordFolder(absTarget); err != nil {
		return nil, err
	}
	return []container.Mount{{Host: dir, Target: ag.ProjectsDir}}, nil
}

// makeStoreDir makes dir, under the store root, a real dir. It goes through
// an os.Root on the store root, never a host path: an earlier run mounted
// the store, so its agent may have left a link anywhere inside it, and a
// link in dir's path is replaced, not followed.
func makeStoreDir(dir string) error {
	rootDir, err := stateRoot()
	if err != nil {
		return err
	}
	name, err := filepath.Rel(rootDir, dir)
	if err != nil {
		return fmt.Errorf("%w", err)
	}
	if err := os.MkdirAll(rootDir, 0o700); err != nil {
		return fmt.Errorf("%w", err)
	}
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		return fmt.Errorf("%w", err)
	}
	defer root.Close()
	if err := ensureAncestors(root, name); err != nil {
		return err
	}
	return ensureDir(root, name)
}

// storeDir is the store for absTarget, agent and profile; it is not created.
func storeDir(absTarget realpath.Path, agentName, profileName string) (string, error) {
	root, err := stateRoot()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(root, folderKey(absTarget), agentName, profileName)
	if err := checkMountHostPath(dir); err != nil {
		return "", fmt.Errorf("agent state: %w", err)
	}
	return dir, nil
}

// recordFolder writes absTarget's path beside its stores, outside any mount.
func recordFolder(absTarget realpath.Path) error {
	root, err := stateRoot()
	if err != nil {
		return err
	}
	project := filepath.Join(root, folderKey(absTarget))
	if err := os.MkdirAll(project, 0o700); err != nil {
		return fmt.Errorf("agent state: %w", err)
	}
	if err := os.WriteFile(filepath.Join(project, folderPathFile), []byte(absTarget.String()+"\n"), 0o600); err != nil {
		return fmt.Errorf("agent state: %w", err)
	}
	return nil
}

// stateRoot is where folders' stores live, beside isolate's firewall logs.
func stateRoot() (string, error) {
	data, err := dataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(data, "projects"), nil
}

// dataDir is isolate's own data dir: every folder's store and the firewall
// logs. No run may mount it.
func dataDir() (string, error) {
	// The XDG spec: a relative value is invalid and must be ignored.
	data := os.Getenv("XDG_DATA_HOME")
	if !filepath.IsAbs(data) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("agent state: %w", err)
		}
		data = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(data, "isolate"), nil
}

// folderKey names a folder's store: its basename, for browsing, plus a
// digest of its resolved path, for uniqueness.
func folderKey(absTarget realpath.Path) string {
	sum := sha256.Sum256([]byte(absTarget.String()))
	return filepath.Base(absTarget.String()) + "-" + hex.EncodeToString(sum[:8])
}

// writeInitial writes the src tree into dir, once. Completion is recorded in a
// marker beside dir, outside the mount the agent can change, and not
// inferred from dir existing: dir may already hold other state (claude's
// projects mount creates it). Until the marker is written, every run copies
// whatever initial files are still missing, keeping files already there, so an
// interrupted write is finished by the next run rather than skipped.
func writeInitial(assets iofs.FS, src, dir string) error {
	marker := filepath.Join(filepath.Dir(dir), "."+filepath.Base(dir)+initialDoneSuffix)
	if _, err := os.Stat(marker); err == nil {
		return nil
	} else if !errors.Is(err, iofs.ErrNotExist) {
		return fmt.Errorf("%w", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("%w", err)
	}
	if err := copyInto(assets, src, dir, ".", keepExisting); err != nil {
		return err
	}
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		return fmt.Errorf("%w", err)
	}
	return nil
}

// syncManaged writes profDir's managed tree over dir, then the shared
// instructions if the profile has them on, and brings each shared skill under
// ag's skills dir up to date, leaving skills the agent created itself alone.
// Another run of the same folder may be reading the store meanwhile, so
// files are replaced one by one, atomically, and never removed first.
func syncManaged(assets iofs.FS, profDir string, instructions bool, ag *agent.Harness, dir string) error {
	if err := copyInto(assets, path.Join(profDir, managedTree), dir, ".", overwrite); err != nil {
		return err
	}
	if instructions {
		if err := syncInstructions(assets, ag, dir); err != nil {
			return err
		}
	}
	if ag.SkillsDir == "" {
		return nil
	}
	skillsDir, err := filepath.Rel(ag.ConfigDir, ag.SkillsDir)
	if err != nil {
		return fmt.Errorf("%w", err)
	}
	skills, err := iofs.ReadDir(assets, sharedSkills)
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
		if err := copyInto(assets, skillSrc, dir, dst, overwrite); err != nil {
			return err
		}
		if err := prune(assets, skillSrc, dir, dst); err != nil {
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

// syncInstructions writes sharedInstructions to ag's InstructionsFile in dir,
// over whatever is there: the file tells the agent it is rewritten every run
// and to keep notes in memory/.
func syncInstructions(assets iofs.FS, ag *agent.Harness, dir string) error {
	if ag.InstructionsFile == "" {
		return fmt.Errorf("SharedInstructions is on, but agent %q %w", ag.Name, errNoInstructions)
	}
	name, err := filepath.Rel(ag.ConfigDir, ag.InstructionsFile)
	if err != nil {
		return fmt.Errorf("%w", err)
	}
	return copyInto(assets, sharedInstructions, dir, name, overwrite)
}
