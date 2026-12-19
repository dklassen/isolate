package planner_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/dklassen/isolate/internal/agent"
	"github.com/dklassen/isolate/internal/ollama"
	"github.com/dklassen/isolate/internal/planner"
)

// fakeCatalog is an Ollama server with a fixed set of models, or one that
// cannot be reached when err is set.
type fakeCatalog struct {
	models []ollama.Model
	err    error
}

func (f fakeCatalog) Models(context.Context) ([]ollama.Model, error) { return f.models, f.err }

// piDefaultRules is the real pi default profile's allowlist, so these tests
// follow its pins rather than copying them.
func piDefaultRules(t *testing.T) []ollama.Rule {
	t.Helper()
	pi, err := agent.Lookup("pi")
	if err != nil {
		t.Fatal(err)
	}
	rules := pi.Profiles["default"].Models()
	if len(rules) < 2 {
		t.Fatalf("pi default allows %d models; these tests need at least 2", len(rules))
	}
	return rules
}

// serverWith is a server holding exactly the models rules pin, under their
// pinned digests, plus one model no profile allows.
func serverWith(rules []ollama.Rule) fakeCatalog {
	var models []ollama.Model
	for _, r := range rules {
		models = append(models, ollama.Model{Name: r.Name(), Digest: r.Digest(), Capabilities: []ollama.Capability{ollama.Tools}, ContextLength: 32768})
	}
	models = append(models, ollama.Model{Name: "unvetted:latest", Digest: "ffff", ContextLength: 8192})
	return fakeCatalog{models: models}
}

// trustedServer is a server with the pi default profile's models.
func trustedServer(t *testing.T) fakeCatalog {
	t.Helper()
	return serverWith(piDefaultRules(t))
}

func planWithCatalog(t *testing.T, catalog ollama.Catalog, req planner.RunRequest) (planner.Planned, error) {
	t.Helper()
	okLookPath := func(string) (string, error) { return "/usr/bin/container", nil }
	req.Agent = "pi"
	req.Network = "open"
	return planner.NewForTest(okLookPath, nil, stateAssets(), catalog).Plan(t.Context(), req) //nolint:wrapcheck // test helper
}

// storeModelIDs reads the model IDs from the models.json written to the
// run's store.
func storeModelIDs(t *testing.T, pl planner.Planned) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(pl.StateDir, "agent", "models.json"))
	if err != nil {
		t.Fatalf("store has no agent/models.json: %v", err)
	}
	var file struct {
		Providers map[string]struct {
			Models []struct {
				ID string `json:"id"`
			} `json:"models"`
		} `json:"providers"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatalf("models.json: %v\n%s", err, data)
	}
	var ids []string
	for _, p := range file.Providers {
		for _, m := range p.Models {
			ids = append(ids, m.ID)
		}
	}
	slices.Sort(ids)
	return ids
}

// Each run's models.json is written fresh from the server: the profile's
// allowed models that are installed, and nothing else the server has.
func TestPlanWritesAllowedInstalledModels(t *testing.T) {
	stateEnv(t)
	rules := piDefaultRules(t)
	// The server lacks the last allowed model: it is not offered.
	server := serverWith(rules[:len(rules)-1])
	pl, err := planWithCatalog(t, server, planner.RunRequest{Folder: folderIn(t)})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	var want []string
	for _, r := range rules[:len(rules)-1] {
		want = append(want, r.Name())
	}
	slices.Sort(want)
	if got := storeModelIDs(t, pl); !slices.Equal(got, want) {
		t.Errorf("models.json lists %q, want %q", got, want)
	}
	if !slices.Contains(pl.Spec.Command, "ollama/"+rules[0].Name()) { // the registry marks the first rule Default
		t.Errorf("command %q does not start the profile's model %q", pl.Spec.Command, rules[0].Name())
	}
}

// A model the profile does not allow never runs, even though the server has
// it, and the refused run leaves no store behind.
func TestPlanRefusesModelNotAllowed(t *testing.T) {
	dataHome, folder := stateEnv(t)
	_, err := planWithCatalog(t, trustedServer(t), planner.RunRequest{
		Folder: folder, Model: "ollama/unvetted:latest",
	})
	if !errors.Is(err, ollama.ErrNotAllowed) {
		t.Fatalf("err = %v, want ErrNotAllowed", err)
	}
	assertNoStores(t, dataHome)
}

// A trusted profile's pinned model served under another digest is other
// weights: the run is refused.
func TestPlanRefusesPinnedModelWithOtherDigest(t *testing.T) {
	dataHome, folder := stateEnv(t)
	server := trustedServer(t)
	server.models[0].Digest = "0000"
	_, err := planWithCatalog(t, server, planner.RunRequest{Folder: folder})
	if !errors.Is(err, ollama.ErrDigestMismatch) {
		t.Fatalf("err = %v, want ErrDigestMismatch", err)
	}
	assertNoStores(t, dataHome)
}

// A profile with an allowlist does not run when isolate cannot check the
// server: it fails closed.
func TestPlanRefusesWhenOllamaUnreachable(t *testing.T) {
	dataHome, folder := stateEnv(t)
	_, err := planWithCatalog(t, fakeCatalog{err: ollama.ErrUnreachable}, planner.RunRequest{Folder: folder})
	if !errors.Is(err, ollama.ErrUnreachable) {
		t.Fatalf("err = %v, want ErrUnreachable", err)
	}
	assertNoStores(t, dataHome)
}

// The banner can say which models the run may use.
func TestPlanReportsAllowedModels(t *testing.T) {
	stateEnv(t)
	rules := piDefaultRules(t)
	pl, err := planWithCatalog(t, trustedServer(t), planner.RunRequest{Folder: folderIn(t)})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	var want []string
	for _, r := range rules {
		want = append(want, r.Name())
	}
	if !slices.Equal(pl.Models, want) {
		t.Errorf("Planned.Models = %q, want %q", pl.Models, want)
	}
}

func folderIn(t *testing.T) string {
	t.Helper()
	folder := filepath.Join(t.TempDir(), "folder")
	if err := os.Mkdir(folder, 0o750); err != nil {
		t.Fatal(err)
	}
	return folder
}

// assertNoStores fails if any folder store was created under dataHome.
func assertNoStores(t *testing.T, dataHome string) {
	t.Helper()
	stores, err := filepath.Glob(filepath.Join(dataHome, "isolate", "projects", "*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(stores) != 0 {
		t.Errorf("a refused run left stores behind: %q", stores)
	}
}

// ctxCatalog is an Ollama server that answers only while the caller's
// context is live.
type ctxCatalog struct{ fakeCatalog }

func (c ctxCatalog) Models(ctx context.Context) ([]ollama.Model, error) {
	if err := ctx.Err(); err != nil {
		return nil, err //nolint:wrapcheck // the test matches it with errors.Is
	}
	return c.fakeCatalog.Models(ctx)
}

// The caller's context bounds the Ollama check: a canceled run is refused
// and writes nothing.
func TestPlanPassesContextToOllama(t *testing.T) {
	dataHome, folder := stateEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	okLookPath := func(string) (string, error) { return "/usr/bin/container", nil }
	_, err := planner.NewForTest(okLookPath, nil, stateAssets(), ctxCatalog{trustedServer(t)}).
		Plan(ctx, planner.RunRequest{Folder: folder, Agent: "pi", Network: "open"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	assertNoStores(t, dataHome)
}

// A profile without model resolution skips the step entirely: no Ollama
// call, so it plans even when the server is down, and writes no catalog.
func TestPlanSkipsModelResolutionWhenProfileOptsOut(t *testing.T) {
	stateEnv(t)
	okLookPath := func(string) (string, error) { return "/usr/bin/container", nil }
	pl, err := planner.NewForTest(okLookPath, nil, nil, fakeCatalog{err: ollama.ErrUnreachable}).
		Plan(t.Context(), planner.RunRequest{Folder: folderIn(t), Agent: "claude", Network: "open"})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if pl.Models != nil {
		t.Errorf("Planned.Models = %q, want none resolved", pl.Models)
	}
}

// modelArg is the --model value in a planned command, or "" when none.
func modelArg(command []string) string {
	if i := slices.Index(command, "--model"); i >= 0 && i+1 < len(command) {
		return command[i+1]
	}
	return ""
}

// pi is handed the model that was checked, in its own naming, whatever form
// --model took, or the profile's marked default without one.
func TestPlanPassesTheCheckedModel(t *testing.T) {
	pi, err := agent.Lookup("pi")
	if err != nil {
		t.Fatal(err)
	}
	def := pi.Profiles["default"].DefaultModel()
	for name, tt := range map[string]struct {
		model string
		want  string
	}{
		"no --model: the marked default":  {"", "ollama/" + def},
		"bare --model gains the provider": {"muse-glimmer-1.5:latest", "ollama/muse-glimmer-1.5:latest"},
		"prefixed --model is kept":        {"ollama/muse-glimmer-1.5:latest", "ollama/muse-glimmer-1.5:latest"},
	} {
		t.Run(name, func(t *testing.T) {
			stateEnv(t)
			req := planner.RunRequest{Folder: folderIn(t), Model: tt.model}
			pl, err := planWithCatalog(t, trustedServer(t), req)
			if err != nil {
				t.Fatalf("Plan: %v", err)
			}
			if got := modelArg(pl.Spec.Command); got != tt.want {
				t.Errorf("--model %q, want %q (command %q)", got, tt.want, pl.Spec.Command)
			}
		})
	}
}

// A profile that skips model resolution passes --model through untouched,
// and passes none when none was given.
func TestPlanPassesModelThroughWhenResolutionSkipped(t *testing.T) {
	okLookPath := func(string) (string, error) { return "/usr/bin/container", nil }
	for name, tt := range map[string]struct{ model, want string }{
		"given":     {"claude-x", "claude-x"},
		"not given": {"", ""},
	} {
		t.Run(name, func(t *testing.T) {
			stateEnv(t)
			pl, err := planner.NewForTest(okLookPath, nil, nil, fakeCatalog{err: ollama.ErrUnreachable}).Plan(t.Context(), planner.RunRequest{
				Folder: folderIn(t), Agent: "claude", Network: "open",
				Model: tt.model,
			})
			if err != nil {
				t.Fatalf("Plan: %v", err)
			}
			if got := modelArg(pl.Spec.Command); got != tt.want {
				t.Errorf("--model %q, want %q (command %q)", got, tt.want, pl.Spec.Command)
			}
		})
	}
}
