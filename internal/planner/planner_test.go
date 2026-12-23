package planner_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dklassen/isolate/internal/container"
	"github.com/dklassen/isolate/internal/planner"
)

// TestPlan exercises Plan at its boundary: the whole request in, the
// container spec (or the fully formed error) out. Filesystem side effects
// land in t.TempDir.
//
//nolint:gocognit,gocyclo,cyclop // one flat table: each row is one boundary case, not control flow; the complexity is the cases themselves
func TestPlan(t *testing.T) {
	pi, err := fixtureAgents(t).Lookup("pi")
	if err != nil {
		t.Fatal(err)
	}
	claude, err := fixtureAgents(t).Lookup("claude")
	if err != nil {
		t.Fatal(err)
	}
	// The --model each fixture pi profile starts with.
	piDefault := fixtureDefault
	piAblated := fixtureAblated

	dir := realTempDir(t)
	folder := filepath.Join(dir, "folder")
	if err := os.MkdirAll(folder, 0o750); err != nil {
		t.Fatal(err)
	}
	resolvedFolder, err := filepath.EvalSymlinks(folder)
	if err != nil {
		t.Fatal(err)
	}
	dataHome := t.TempDir()
	t.Setenv("XDG_DATA_HOME", dataHome)
	// Run log dirs are resolved; t.TempDir may sit behind a symlink (macOS).
	resolvedData, err := filepath.EvalSymlinks(dataHome)
	if err != nil {
		t.Fatal(err)
	}
	// claude's profiles ship no files in this fixture: its store starts empty.
	claudeStore := container.Mount{
		Host:   filepath.Join(dataHome, "isolate", "projects", storeKey(resolvedFolder), "claude", "default"),
		Target: claude.ConfigDir,
	}
	// pi's profiles ship files (ablatedAssets), so a pi run mounts its store.
	piStore := container.Mount{
		Host:   filepath.Join(dataHome, "isolate", "projects", storeKey(resolvedFolder), "pi", "default"),
		Target: pi.ConfigDir,
	}
	secrets := filepath.Join(dir, "secrets.env")
	fwParent := filepath.Join(dir, "firewall")
	colonDir := filepath.Join(dir, "config:bad")
	plainFile := filepath.Join(dir, "plain")
	for _, f := range []struct {
		path string
		body string
	}{{secrets, "GH_TOKEN=x"}, {plainFile, "x"}} {
		if err := os.WriteFile(f.path, []byte(f.body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(colonDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(fwParent, 0o750); err != nil {
		t.Fatal(err)
	}

	okLookPath := func(string) (string, error) { return "/usr/bin/container", nil }
	missingBin := func(string) (string, error) { return "", exec.ErrNotFound }
	fixedNow := func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) }

	tests := []struct {
		name     string
		req      planner.RunRequest
		lookPath func(string) (string, error)
		now      func() time.Time // non-nil: stamp run-log dirs with this clock
		want     *container.Spec  // non-nil: deep-compare the whole spec
		wantErr  error            // errors.Is target
		wantMsg  string           // non-empty: err must contain this exact substring
		check    func(t *testing.T, req planner.RunRequest, c container.Spec)
	}{{
		name: "minimal pi run",
		req: planner.RunRequest{
			Folder: folder, Agent: "pi", Memory: "4g",
		},
		check: func(t *testing.T, _ planner.RunRequest, c container.Spec) {
			t.Helper()
			// The firewall log goes to a fresh, randomly named dir in the
			// data dir, so it is checked apart from the rest of the spec.
			fwMount := c.Mounts[len(c.Mounts)-1]
			if fwMount.Target != container.FirewallLogDir || filepath.Dir(fwMount.Host) != filepath.Join(resolvedData, "isolate", "firewall") {
				t.Fatalf("last mount = %+v, want a run dir in the default firewall log dir", fwMount)
			}
			c.Mounts = c.Mounts[:len(c.Mounts)-1]
			want := container.Spec{
				Image: container.ImageRef,
				Host:  container.Host(),
				// pi's default profile: the services mode, granted the
				// catalog its models imply, on the catalog's own port.
				Net:     container.Net{Network: container.HostOnlyNetwork(), Egress: []container.Port{fakePort}},
				Mounts:  []container.Mount{{Host: resolvedFolder, Target: "/workspace"}, piStore},
				Memory:  "4g",
				Command: []string{"pi", "--model", piDefault},
			}
			if !reflect.DeepEqual(c, want) {
				t.Fatalf("spec =\n%+v\nwant\n%+v", c, want)
			}
		},
	}, {
		name: "claude without profile files gets a store all the same",
		req: planner.RunRequest{
			Folder: folder, Agent: "claude", Memory: "4g",
		},
		want: &container.Spec{
			Image: container.ImageRef,
			Host:  container.Host(),
			// claude's default profile is open: no firewall.
			Net: container.Net{Network: container.DefaultNetwork()},
			Mounts: []container.Mount{
				{Host: resolvedFolder, Target: "/workspace"},
				claudeStore,
			},
			Memory:  "4g",
			Command: []string{"claude"},
		},
	}, {
		name:    "empty folder is rejected, not taken as the working dir",
		req:     planner.RunRequest{Folder: "", Agent: "pi"},
		wantMsg: "<folder>: empty path",
	}, {
		name:    "empty secrets file is rejected, not taken as the working dir",
		req:     planner.RunRequest{Folder: folder, Agent: "pi", SecretsFiles: []string{""}},
		wantMsg: "--secrets-file: empty path",
	}, {
		name:    "missing folder is rejected, not created",
		req:     planner.RunRequest{Folder: filepath.Join(dir, "nope"), Agent: "pi"},
		wantMsg: "nope does not exist; create it first",
	}, {
		name:    "folder is not a directory",
		req:     planner.RunRequest{Folder: plainFile, Agent: "pi"},
		wantMsg: "is not a directory",
	}, {
		name:    "colon in mount path",
		req:     planner.RunRequest{Folder: colonDir, Agent: "pi"},
		wantMsg: "must not contain",
	}, {
		name:    "firewall-log parent missing",
		req:     planner.RunRequest{Folder: folder, Agent: "pi", FirewallLog: filepath.Join(dir, "nofirewall")},
		wantMsg: "does not exist",
	}, {
		name:    "firewall-log parent is a file",
		req:     planner.RunRequest{Folder: folder, Agent: "pi", FirewallLog: plainFile},
		wantMsg: "is not a directory",
	}, {
		name: "firewall-log dir is mounted and unique per run",
		req: planner.RunRequest{
			Folder: folder, Agent: "pi", Memory: "4g", FirewallLog: fwParent,
		},
		lookPath: okLookPath,
		now:      fixedNow,
		check: func(t *testing.T, req planner.RunRequest, c container.Spec) {
			t.Helper()
			last := c.Mounts[len(c.Mounts)-1]
			if last.Target != container.FirewallLogDir {
				t.Fatalf("last mount target = %q, want %q", last.Target, container.FirewallLogDir)
			}
			if _, err := os.Stat(last.Host); err != nil {
				t.Fatalf("run log dir was not created: %v", err)
			}
			// The same injected clock must not reuse the dir name: the
			// random suffix is what keeps concurrent runs apart.
			again, err := newPlanner(t, okLookPath, fixedNow, ablatedAssets(), fixtureAgents(t), fixtureServer()).Plan(t.Context(), req)
			if err != nil {
				t.Fatalf("second Plan: %v", err)
			}
			second := again.Spec.Mounts[len(again.Spec.Mounts)-1]
			if second.Host == last.Host {
				t.Fatalf("two runs with the same clock shared %q", last.Host)
			}
		},
	}, {
		name: "secrets files resolve to env files",
		req: planner.RunRequest{
			Folder: folder, Agent: "pi", Memory: "4g",
			SecretsFiles: []string{secrets},
		},
		check: func(t *testing.T, _ planner.RunRequest, c container.Spec) {
			t.Helper()
			if want := []string{secrets}; !slices.Equal(c.EnvFiles, want) {
				t.Fatalf("env files = %v, want %v", c.EnvFiles, want)
			}
		},
	}, {
		name: "model and agent args order the command",
		req: planner.RunRequest{
			Folder: folder, Agent: "pi", Memory: "4g",
			Model: piDefault, AgentArgs: []string{"--resume", "-x"},
		},
		check: func(t *testing.T, _ planner.RunRequest, c container.Spec) {
			t.Helper()
			want := []string{"pi", "--model", piDefault, "--resume", "-x"}
			if !slices.Equal(c.Command, want) {
				t.Fatalf("command = %v, want %v", c.Command, want)
			}
		},
	}, {
		name:     "missing container binary",
		req:      planner.RunRequest{Folder: folder, Agent: "pi"},
		lookPath: missingBin,
		wantMsg:  "cannot find 'container' in PATH",
	}, {
		name: "profile sets model and network",
		req:  planner.RunRequest{Folder: folder, Agent: "pi", Profile: "ablated"},
		check: func(t *testing.T, _ planner.RunRequest, c container.Spec) {
			t.Helper()
			if want := []string{"pi", "--model", piAblated}; !slices.Equal(c.Command, want) {
				t.Errorf("command = %v, want %v from pi's ablated profile", c.Command, want)
			}
			if want := (container.Net{Network: container.HostOnlyNetwork(), Egress: []container.Port{fakePort}}); !reflect.DeepEqual(c.Net, want) {
				t.Errorf("net = %+v, want the ablated profile's services mode, %+v", c.Net, want)
			}
		},
	}, {
		name:    "unknown profile is rejected by name",
		req:     planner.RunRequest{Folder: folder, Agent: "pi", Profile: "nope"},
		wantMsg: `--profile: "nope" is not a profile of agent "pi"`,
	}, {
		name:    "a profile belongs to one agent",
		req:     planner.RunRequest{Folder: folder, Agent: "claude", Profile: "ablated"},
		wantMsg: `--profile: "ablated" is not a profile of agent "claude"`,
	}}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := tt.req
			req.TTY = false
			lookPath := tt.lookPath
			if lookPath == nil {
				// The real lookup would make the test depend on the host having container.
				lookPath = okLookPath
			}
			pl, err := newPlanner(t, lookPath, tt.now, ablatedAssets(), fixtureAgents(t), fixtureServer()).Plan(t.Context(), req)
			if tt.wantErr != nil || tt.wantMsg != "" {
				if err == nil || (tt.wantErr != nil && !errors.Is(err, tt.wantErr)) {
					t.Fatalf("err = %v, want it to match %v", err, tt.wantErr)
				}
				if tt.wantMsg != "" && !strings.Contains(err.Error(), tt.wantMsg) {
					t.Fatalf("err = %v, want it to contain %q", err, tt.wantMsg)
				}
				return
			}
			if err != nil {
				t.Fatalf("Plan: %v", err)
			}
			if tt.want != nil && !reflect.DeepEqual(pl.Spec, *tt.want) {
				t.Fatalf("spec =\n%+v\nwant\n%+v", pl.Spec, *tt.want)
			}
			if tt.check != nil {
				tt.check(t, req, pl.Spec)
			}
		})
	}
}
