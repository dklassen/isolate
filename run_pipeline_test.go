package main

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/dklassen/isolate/internal/container"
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

// pipelinePlanner returns a Planner whose LookPath resolves without needing a
// real container CLI on PATH.
func pipelinePlanner() planner.Planner {
	return planner.Planner{LookPath: func(string) (string, error) { return "/fake/container", nil }}
}

func TestRunPipelineChecksThenRuns(t *testing.T) {
	dir := t.TempDir()
	rt := &recordingRuntime{}
	var gotBin string
	var out bytes.Buffer
	code, err := runPipeline(context.Background(), pipelinePlanner(), planner.RunRequest{
		Folder:  dir,
		Agent:   "pi",
		Network: "ollama",
		Memory:  "4g",
	}, func(bin string) container.Runtime { gotBin = bin; return rt }, &out)
	if err != nil {
		t.Fatalf("runPipeline: %v", err)
	}
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if gotBin != "/fake/container" {
		t.Fatalf("runtime built with bin %q, want /fake/container", gotBin)
	}
	if len(rt.checked) != 1 || len(rt.ran) != 1 {
		t.Fatalf("Check/Run calls = %d/%d, want 1/1", len(rt.checked), len(rt.ran))
	}
	if !reflect.DeepEqual(rt.checked[0], rt.ran[0]) {
		t.Fatal("Run spec != Check spec")
	}
	for _, want := range []string{"--- Container Sandbox Active ---", "Isolating to:", "Network: ollama"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("banner missing %q; got %q", want, out.String())
		}
	}
}

func TestRunPipelineCheckFailureStopsBeforeRun(t *testing.T) {
	dir := t.TempDir()
	rt := &recordingRuntime{checkErr: errCheckFailed}
	var out bytes.Buffer
	code, err := runPipeline(context.Background(), pipelinePlanner(), planner.RunRequest{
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
	var out bytes.Buffer
	code, err := runPipeline(context.Background(), pipelinePlanner(), planner.RunRequest{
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
	var out bytes.Buffer
	code, err := runPipeline(ctx, pipelinePlanner(), planner.RunRequest{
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
