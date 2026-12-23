package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/dklassen/isolate/internal/agent"
	"github.com/dklassen/isolate/internal/container"
	"github.com/dklassen/isolate/internal/network"
	"github.com/dklassen/isolate/internal/ollama"
	"github.com/dklassen/isolate/internal/planner"
	"github.com/dklassen/isolate/internal/service"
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
	p, err := planner.New(pipelineAssets, pipelineAgents(t), pipelineOllama)
	if err != nil {
		t.Fatalf("planner.New: %v", err)
	}
	return p, bin
}

// pipelineAssets ships a file for pi's default profile: a profile that
// resolves models needs a store for its catalog, or Plan refuses the run.
var pipelineAssets = fstest.MapFS{
	"agents/pi/profiles/default/initial/agent/settings.json": {Data: []byte("{}")},
}

// pipelineAgents is pi as isolate defines it, with a profile of the tests'
// own: two allowed models, so the banner's count is the tests' to know.
func pipelineAgents(t *testing.T) agent.Harnesses {
	t.Helper()
	builtin, err := agent.Builtin()
	if err != nil {
		t.Fatal(err)
	}
	def, err := agent.NewProfile(agent.WithNetwork(network.Services()), agent.WithServices(ollama.ServiceName), agent.WithModels(
		agent.Default(ollama.Named("test-model:1")),
		ollama.Named("test-other:1"),
	))
	if err != nil {
		t.Fatal(err)
	}
	pi := *builtin["pi"]
	pi.Profiles = map[string]agent.Profile{"default": def}
	return agent.Harnesses{"pi": &pi}
}

// fakeOllama is an Ollama server holding a fixed set of models.
type fakeOllama []ollama.Model

func (f fakeOllama) Models(context.Context) ([]ollama.Model, error) { return f, nil }

// pipelinePort is where fakeOllama listens: not Ollama's default.
const pipelinePort = 21434

func (fakeOllama) Name() service.Name { return ollama.ServiceName }
func (fakeOllama) Port() int          { return pipelinePort }

func (fakeOllama) OpenAIURL(host string) string {
	return "http://" + net.JoinHostPort(host, strconv.Itoa(pipelinePort)) + "/v1"
}

// pipelineOllama holds both of pipelineAgents' models.
var pipelineOllama = fakeOllama{{Name: "test-model:1"}, {Name: "test-other:1"}}

func TestRunPipelineChecksThenRuns(t *testing.T) {
	dir := t.TempDir()
	rt := &recordingRuntime{}
	pl, bin := pipelinePlanner(t)
	var gotBin string
	var out bytes.Buffer
	code, err := runPipeline(context.Background(), pl, planner.RunRequest{
		Folder: dir,
		Agent:  "pi",
		Memory: "4g",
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
	for _, want := range []string{"--- Container Sandbox Active ---", "Isolating to:", "Network: services: host only, no internet, firewalled to ollama (tcp/21434)\n", "Models: 2\n"} {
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
		Folder: dir,
		Agent:  "pi",
		Memory: "4g",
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
		Folder: dir,
		Agent:  "pi",
		Memory: "4g",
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

// The agent's own exit status is isolate's: a container that exits non-zero
// is not an isolate error.
func TestRunPipelinePassesThroughExitCode(t *testing.T) {
	runErr := exec.CommandContext(context.Background(), "sh", "-c", "exit 7").Run()
	if _, ok := errors.AsType[*exec.ExitError](runErr); !ok {
		t.Fatalf("setup: runErr = %v, want *exec.ExitError", runErr)
	}
	pl, _ := pipelinePlanner(t)
	code, err := runPipeline(context.Background(), pl, planner.RunRequest{
		Folder: t.TempDir(),
		Agent:  "pi",
	}, func(string) container.Runtime { return &recordingRuntime{runErr: runErr} }, io.Discard)
	if err != nil {
		t.Fatalf("runPipeline: %v", err)
	}
	if code != 7 {
		t.Fatalf("exit code = %d, want 7", code)
	}
}

// TestRunPipelineCanceledContextSurfacesCancellation locks in that a canceled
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
		Folder: dir,
		Agent:  "pi",
		Memory: "4g",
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
