package planner_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"testing/fstest"

	"github.com/dklassen/isolate/internal/agent"
	"github.com/dklassen/isolate/internal/ollama"
	"github.com/dklassen/isolate/internal/planner"
	"github.com/dklassen/isolate/internal/service"
)

// fakeCatalog is an Ollama server with a fixed set of models, or one that
// cannot be reached when err is set.
type fakeCatalog struct {
	models []ollama.Model
	err    error
}

func (f fakeCatalog) Models(context.Context) ([]ollama.Model, error) { return f.models, f.err }

// fakePort is where fakeCatalog listens: not Ollama's default, so nothing
// that hard-codes 11434 can pass for reading the catalog.
const fakePort = 21434

func (fakeCatalog) Name() service.Name { return ollama.ServiceName }
func (fakeCatalog) Port() int          { return fakePort }

func (fakeCatalog) OpenAIURL(host string) string {
	return "http://" + net.JoinHostPort(host, strconv.Itoa(fakePort)) + "/v1"
}

func planWithCatalog(t *testing.T, catalog service.Service, req planner.RunRequest) (planner.Planned, error) {
	t.Helper()
	okLookPath := func(string) (string, error) { return "/usr/bin/container", nil }
	req.Agent = "pi"
	return newPlanner(t, okLookPath, nil, stateAssets(), fixtureAgents(t), catalog).Plan(t.Context(), req) //nolint:wrapcheck // test helper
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
	for name, tt := range map[string]struct {
		server fakeCatalog
		want   []string
	}{
		"all allowed installed": {fixtureServer(), []string{fixtureDefault, fixtureOther}},
		"one allowed missing":   {fixtureServer().without(fixtureOther), []string{fixtureDefault}},
	} {
		t.Run(name, func(t *testing.T) {
			stateEnv(t)
			pl, err := planWithCatalog(t, tt.server, planner.RunRequest{Folder: folderIn(t)})
			if err != nil {
				t.Fatalf("Plan: %v", err)
			}
			want := slices.Sorted(slices.Values(tt.want))
			if got := storeModelIDs(t, pl); !slices.Equal(got, want) {
				t.Errorf("models.json lists %q, want %q", got, want)
			}
		})
	}
}

// A model the profile does not allow never runs, even though the server has
// it, and the refused run leaves no store behind.
func TestPlanRefusesModelNotAllowed(t *testing.T) {
	dataHome, folder := stateEnv(t)
	_, err := planWithCatalog(t, fixtureServer(), planner.RunRequest{
		Folder: folder, Model: fixtureUnvetted,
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
	_, err := planWithCatalog(t, fixtureServer().withDigest(fixtureDefault, "0000"), planner.RunRequest{Folder: folder})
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
	pl, err := planWithCatalog(t, fixtureServer(), planner.RunRequest{Folder: folderIn(t)})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	// In allowlist order.
	if want := []string{fixtureDefault, fixtureOther}; !slices.Equal(pl.Models, want) {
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
	_, err := newPlanner(t, okLookPath, nil, stateAssets(), fixtureAgents(t), ctxCatalog{fixtureServer()}).
		Plan(ctx, planner.RunRequest{Folder: folder, Agent: "pi"})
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
	pl, err := newPlanner(t, okLookPath, nil, stateAssets(), fixtureAgents(t), fakeCatalog{err: ollama.ErrUnreachable}).
		Plan(t.Context(), planner.RunRequest{Folder: folderIn(t), Agent: "claude"})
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

// pi is handed the model that was checked: --model's, or the profile's
// marked default without one.
func TestPlanPassesTheCheckedModel(t *testing.T) {
	for name, tt := range map[string]struct {
		model string
		want  string
	}{
		"no --model: the marked default": {"", fixtureDefault},
		"--model: another allowed model": {fixtureOther, fixtureOther},
	} {
		t.Run(name, func(t *testing.T) {
			stateEnv(t)
			req := planner.RunRequest{Folder: folderIn(t), Model: tt.model}
			pl, err := planWithCatalog(t, fixtureServer(), req)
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
			pl, err := newPlanner(t, okLookPath, nil, stateAssets(), fixtureAgents(t), fakeCatalog{err: ollama.ErrUnreachable}).Plan(t.Context(), planner.RunRequest{
				Folder: folderIn(t), Agent: "claude",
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

// --model names a model by its Ollama name only: a provider prefix is not
// part of it, so a prefixed name is not on the allowlist.
func TestPlanRefusesPrefixedModel(t *testing.T) {
	dataHome, folder := stateEnv(t)
	_, err := planWithCatalog(t, fixtureServer(), planner.RunRequest{Folder: folder, Model: "ollama/" + fixtureOther})
	if !errors.Is(err, ollama.ErrNotAllowed) {
		t.Fatalf("err = %v, want ErrNotAllowed", err)
	}
	assertNoStores(t, dataHome)
}

// prefixingCatalog is an agent catalog whose --model names a model its own
// way, as a future agent's might.
type prefixingCatalog struct{ agent.ModelCatalog }

func (prefixingCatalog) Ref(name string) string { return "local:" + name }

// The planner names the checked model the way the agent's catalog says, so
// an agent with its own --model form needs no planner change.
func TestPlanNamesTheModelThroughTheAgentCatalog(t *testing.T) {
	stateEnv(t)
	agents := fixtureAgents(t)
	pi := *agents["pi"]
	pi.Models = prefixingCatalog{pi.Models}
	agents["pi"] = &pi
	okLookPath := func(string) (string, error) { return "/usr/bin/container", nil }
	pl, err := newPlanner(t, okLookPath, nil, stateAssets(), agents, fixtureServer()).
		Plan(t.Context(), planner.RunRequest{Folder: folderIn(t), Agent: "pi"})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if got, want := modelArg(pl.Spec.Command), "local:"+fixtureDefault; got != want {
		t.Errorf("--model %q, want %q", got, want)
	}
}

// A profile that resolves models but ships no files still has a store, so
// its catalog is written there: the catalog never depends on the assets.
func TestPlanModelProfileWithoutFilesWritesCatalogToStore(t *testing.T) {
	stateEnv(t)
	okLookPath := func(string) (string, error) { return "/usr/bin/container", nil }
	pl, err := newPlanner(t, okLookPath, nil, fstest.MapFS{}, fixtureAgents(t), fixtureServer()).
		Plan(t.Context(), planner.RunRequest{Folder: t.TempDir(), Agent: "pi"})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if got := storeModelIDs(t, pl); !slices.Equal(got, []string{fixtureDefault, fixtureOther}) {
		t.Fatalf("catalog = %v, want the allowed models the server has", got)
	}
}

// Each folder × agent × profile store is built from the assets, so a Planner
// without them is a wiring mistake, refused at startup rather than on the
// first run.
func TestNewRefusesNilAssets(t *testing.T) {
	if _, err := planner.New(nil, fixtureAgents(t), fixtureServer()); err == nil {
		t.Fatal("New succeeded with nil assets, want an error")
	}
}

func TestPlanCatalogWinsOverShippedModelsFile(t *testing.T) {
	stateEnv(t)
	assets := stateAssets()
	assets["agents/pi/profiles/default/managed/agent/models.json"] = &fstest.MapFile{Data: []byte(`{"providers":{"any":{"models":[{"id":"anything"}]}}}`)}
	okLookPath := func(string) (string, error) { return "/usr/bin/container", nil }
	pl, err := newPlanner(t, okLookPath, nil, assets, fixtureAgents(t), fixtureServer()).
		Plan(t.Context(), planner.RunRequest{Folder: t.TempDir(), Agent: "pi"})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if got := storeModelIDs(t, pl); !slices.Equal(got, []string{fixtureDefault, fixtureOther}) {
		t.Fatalf("catalog = %v, want the resolved models, not the shipped file", got)
	}
}
