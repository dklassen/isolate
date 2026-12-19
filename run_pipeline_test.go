package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/dklassen/isolate/internal/agent"
	"github.com/dklassen/isolate/internal/container"
	"github.com/dklassen/isolate/internal/ollama"
	"github.com/dklassen/isolate/internal/planner"
)

// Errors the recordingRuntime fake returns; sentinels so tests can match
// them and err113 is satisfied.
var (
	errCheckFailed = errors.New("check failed")
	errRunFailed   = errors.New("run failed")
)

// recordingRuntime is a container.Runtime that records the spec Check and Run
// received, so runPipeline's wiring can be asserted without a real container
// CLI.
type recordingRuntime struct {
	checked  []container.Spec
	ran      []container.Spec
	checkErr error
	runErr   error
}

func (r *recordingRuntime) Check(_ context.Context, spec container.Spec) error {
	r.checked = append(r.checked, spec)
	return r.checkErr
}

func (r *recordingRuntime) Run(_ context.Context, spec container.Spec) error {
	r.ran = append(r.ran, spec)
	return r.runErr
}

// pipelinePlanner returns a Planner plus the path of a fake "container"
// executable the test puts on a controlled PATH: Plan resolves the CLI via
// the real exec.LookPath, with no injection seam and no real container
// installation required.
func pipelinePlanner(t *testing.T) (pl planner.Planner, bin string) {
	t.Helper()
	// ollama runs log to isolate's data dir by default: keep it off the
	// host's real one.
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	binDir := t.TempDir()
	bin = filepath.Join(binDir, "container")
	// 0600 then chmod: gosec G306/G302 reject perms above 0600, but
	// exec.LookPath only finds executables.
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o600); err != nil {
		t.Fatalf("write fake container: %v", err)
	}
	//nolint:gosec // the fake container CLI must be executable to be found
	if err := os.Chmod(bin, 0o755); err != nil {
		t.Fatalf("chmod fake container: %v", err)
	}
	t.Setenv("PATH", binDir)
	return planner.New(nil, allowedServer(t)), bin
}

// fakeOllama is an Ollama server holding a fixed set of models.
type fakeOllama []ollama.Model

func (f fakeOllama) Models(context.Context) ([]ollama.Model, error) { return f, nil }

// allowedServer is an Ollama server holding every model pi's profiles
// allow, under the digests they pin.
func allowedServer(t *testing.T) fakeOllama {
	t.Helper()
	pi, err := agent.Lookup("pi")
	if err != nil {
		t.Fatal(err)
	}
	digests := map[string]string{}
	for _, prof := range pi.Profiles {
		for _, r := range prof.Models() {
			if d, ok := digests[r.Name()]; !ok || d == "" {
				digests[r.Name()] = r.Digest()
			}
		}
	}
	var models fakeOllama
	for name, digest := range digests {
		models = append(models, ollama.Model{Name: name, Digest: digest})
	}
	return models
}

func TestRunPipelineChecksThenRuns(t *testing.T) {
	dir := t.TempDir()
	rt := &recordingRuntime{}
	pl, bin := pipelinePlanner(t)
	var gotBin string
	var out bytes.Buffer
	code, err := runPipeline(context.Background(), pl, planner.RunRequest{
		Folder:  dir,
		Agent:   "pi",
		Network: "ollama",
		Memory:  "4g",
	}, func(b string) container.Runtime { gotBin = b; return rt }, &out)
	if err != nil {
		t.Fatalf("runPipeline: %v", err)
	}
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if gotBin != bin {
		t.Fatalf("runtime built with bin %q, want %q", gotBin, bin)
	}
	if len(rt.checked) != 1 || len(rt.ran) != 1 {
		t.Fatalf("Check/Run calls = %d/%d, want 1/1", len(rt.checked), len(rt.ran))
	}
	if !reflect.DeepEqual(rt.checked[0], rt.ran[0]) {
		t.Fatal("Run spec != Check spec")
	}
	for _, want := range []string{"--- Container Sandbox Active ---", "Isolating to:", "Network: ollama", "Models: 3\n"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("banner missing %q; got %q", want, out.String())
		}
	}
}

func TestRunPipelineCheckFailureStopsBeforeRun(t *testing.T) {
	dir := t.TempDir()
	rt := &recordingRuntime{checkErr: errCheckFailed}
	pl, _ := pipelinePlanner(t)
	var out bytes.Buffer
	code, err := runPipeline(context.Background(), pl, planner.RunRequest{
		Folder:  dir,
		Agent:   "pi",
		Network: "ollama",
		Memory:  "4g",
	}, func(string) container.Runtime { return rt }, &out)
	if err == nil || err.Error() != "check failed" {
		t.Fatalf("err = %v, want %q", err, "check failed")
	}
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if len(rt.ran) != 0 {
		t.Fatalf("Run called %d times, want 0", len(rt.ran))
	}
	if out.Len() != 0 {
		t.Fatalf("banner printed despite Check failure: %q", out.String())
	}
}

func TestRunPipelineRunErrorSurfaced(t *testing.T) {
	dir := t.TempDir()
	rt := &recordingRuntime{runErr: errRunFailed}
	pl, _ := pipelinePlanner(t)
	var out bytes.Buffer
	code, err := runPipeline(context.Background(), pl, planner.RunRequest{
		Folder:  dir,
		Agent:   "pi",
		Network: "ollama",
		Memory:  "4g",
	}, func(string) container.Runtime { return rt }, &out)
	if err == nil || err.Error() != "run failed" {
		t.Fatalf("err = %v, want %q", err, "run failed")
	}
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if len(rt.ran) != 1 {
		t.Fatalf("Run called %d times, want 1", len(rt.ran))
	}
}

// TestRunPipelineCanceledContextSurfacesCancellation locks in that a canceled
// The agent's own exit status is isolate's: a container that exits non-zero
// is not an isolate error.
func TestRunPipelinePassesThroughExitCode(t *testing.T) {
	runErr := exec.CommandContext(context.Background(), "sh", "-c", "exit 7").Run()
	if _, ok := errors.AsType[*exec.ExitError](runErr); !ok {
		t.Fatalf("setup: runErr = %v, want *exec.ExitError", runErr)
	}
	pl, _ := pipelinePlanner(t)
	code, err := runPipeline(context.Background(), pl, planner.RunRequest{
		Folder:  t.TempDir(),
		Agent:   "pi",
		Network: "ollama",
	}, func(string) container.Runtime { return &recordingRuntime{runErr: runErr} }, io.Discard)
	if err != nil {
		t.Fatalf("runPipeline: %v", err)
	}
	if code != 7 {
		t.Fatalf("exit code = %d, want 7", code)
	}
}

// ctx beats the *exec.ExitError mapping: exec.CommandContext reports a killed
// container as an *exec.ExitError, which must not surface as the killed
// process's exit status.
func TestRunPipelineCanceledContextSurfacesCancellation(t *testing.T) {
	// A genuine *exec.ExitError with a distinctive exit code, the shape a
	// killed `container run` would take.
	runErr := exec.CommandContext(context.Background(), "sh", "-c", "exit 3").Run()
	if _, ok := errors.AsType[*exec.ExitError](runErr); !ok {
		t.Fatalf("setup: runErr = %v, want *exec.ExitError", runErr)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	dir := t.TempDir()
	rt := &recordingRuntime{runErr: runErr}
	pl, _ := pipelinePlanner(t)
	var out bytes.Buffer
	code, err := runPipeline(ctx, pl, planner.RunRequest{
		Folder:  dir,
		Agent:   "pi",
		Network: "ollama",
		Memory:  "4g",
	}, func(string) container.Runtime { return rt }, &out)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if len(rt.ran) != 1 {
		t.Fatalf("Run called %d times, want 1", len(rt.ran))
	}
}

// The shipped binary's own embedded profiles create a working pi store, and
// the banner says where it is.
func TestRunPipelineCreatesStoreFromBundledProfiles(t *testing.T) {
	pipelinePlanner(t) // only for the fake container CLI on PATH
	dataHome := t.TempDir()
	t.Setenv("XDG_DATA_HOME", dataHome)
	var out bytes.Buffer
	_, err := runPipeline(context.Background(), planner.New(bundledAssets(), allowedServer(t)), planner.RunRequest{
		Folder:  t.TempDir(),
		Agent:   "pi",
		Network: "ollama",
	}, func(string) container.Runtime { return &recordingRuntime{} }, &out)
	if err != nil {
		t.Fatalf("runPipeline: %v", err)
	}
	stores, err := filepath.Glob(filepath.Join(dataHome, "isolate", "projects", "*", "pi", "default"))
	if err != nil || len(stores) != 1 {
		t.Fatalf("stores = %v (err %v), want one pi default store", stores, err)
	}
	if want := "Agent state: " + stores[0] + "\n"; !strings.Contains(out.String(), want) {
		t.Errorf("banner %q lacks %q", out.String(), want)
	}
	for _, f := range []string{"AGENTS.md", "settings.json", "APPEND_SYSTEM.md", "models.json", "skills/grill-me/SKILL.md"} {
		if _, err := os.Stat(filepath.Join(stores[0], "agent", filepath.FromSlash(f))); err != nil {
			t.Errorf("store lacks agent/%s: %v", f, err)
		}
	}
}

// The checked-in ablated profile gets its own store with no memory file and
// no isolate instructions.
func TestRunPipelineAblatedProfileStore(t *testing.T) {
	pipelinePlanner(t) // only for the fake container CLI on PATH
	dataHome := t.TempDir()
	t.Setenv("XDG_DATA_HOME", dataHome)
	_, err := runPipeline(context.Background(), planner.New(bundledAssets(), allowedServer(t)), planner.RunRequest{
		Profile: "ablated",
		Folder:  t.TempDir(),
		Agent:   "pi",
		Network: "ollama",
	}, func(string) container.Runtime { return &recordingRuntime{} }, io.Discard)
	if err != nil {
		t.Fatalf("runPipeline: %v", err)
	}
	stores, err := filepath.Glob(filepath.Join(dataHome, "isolate", "projects", "*", "pi", "ablated"))
	if err != nil || len(stores) != 1 {
		t.Fatalf("stores = %v (err %v), want one pi ablated store", stores, err)
	}
	for _, f := range []string{"AGENTS.md", "APPEND_SYSTEM.md"} {
		if _, err := os.Stat(filepath.Join(stores[0], "agent", f)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("ablated store has agent/%s (err %v), want none", f, err)
		}
	}
}
