package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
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

// pipelinePlanner returns a Planner plus the path of a fake "container"
// executable the test puts on a controlled PATH: Plan resolves the CLI via
// the real exec.LookPath, with no injection seam and no real container
// installation required.
func pipelinePlanner(t *testing.T) (pl planner.Planner, bin string) {
	t.Helper()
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
	return planner.New(), bin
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
	for _, want := range []string{"--- Container Sandbox Active ---", "Isolating to:", "Network: ollama"} {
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
