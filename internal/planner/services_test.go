package planner_test

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/dklassen/isolate/internal/agent"
	"github.com/dklassen/isolate/internal/container"
	"github.com/dklassen/isolate/internal/network"
	"github.com/dklassen/isolate/internal/ollama"
	"github.com/dklassen/isolate/internal/planner"
	"github.com/dklassen/isolate/internal/service"
)

// extraService is a host service isolate has no logic for: only a name and
// a port an agent may use.
type extraService struct {
	name service.Name
	port int
}

func (e extraService) Name() service.Name { return e.name }
func (e extraService) Port() int          { return e.port }

var extra = extraService{"extra", 9999}

func okLookPath(string) (string, error) { return "/usr/bin/container", nil }

// withPiDefault is the fixture registry with pi's default profile built from
// opts (it keeps the default's store files).
func withPiDefault(t *testing.T, opts ...agent.ProfileOption) agent.Harnesses {
	t.Helper()
	agents := fixtureAgents(t)
	pi := *agents["pi"]
	pi.Profiles = map[string]agent.Profile{"default": profile(t, opts...)}
	agents["pi"] = &pi
	return agents
}

var piModels = agent.WithModels(agent.Default(ollama.Pinned(fixtureDefault, fixtureDefaultDigest)))

// A profile naming a service isolate doesn't know stops isolate before any
// run, naming the agent, profile and service; so do services that can't
// form a set.
func TestNewRefusesUnknownOrInvalidServices(t *testing.T) {
	unknown := withPiDefault(t, piModels, agent.WithNetwork(network.Services()), agent.WithServices(ollama.ServiceName, "typo"))
	for name, tt := range map[string]struct {
		agents   planner.Agents
		services []service.Service
		want     []string
	}{
		"unknown service":  {unknown, nil, []string{"pi/default", `"typo"`, "ollama"}},
		"duplicate port":   {fixtureAgents(t), []service.Service{extraService{"x", fakePort}}, []string{"port"}},
		"duplicate name":   {fixtureAgents(t), []service.Service{extraService{ollama.ServiceName, 1}}, []string{"ollama"}},
		"nil service":      {fixtureAgents(t), []service.Service{nil}, []string{"nil"}},
		"unknown, granted": {unknown, []service.Service{extraService{"other", 1}}, []string{`"typo"`, "ollama, other"}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := planner.NewForTest(okLookPath, nil, stateAssets(), tt.agents, append([]service.Service{fixtureServer()}, tt.services...)...)
			if err == nil {
				t.Fatal("NewForTest succeeded, want an error")
			}
			for _, w := range tt.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("err = %q, want it to contain %q", err, w)
				}
			}
		})
	}
	if _, err := planner.NewForTest(okLookPath, nil, stateAssets(), fixtureAgents(t), fixtureServer()); err != nil {
		t.Errorf("fixture registry: %v", err)
	}
}

// With several bad profiles, the one reported is always the same: first by
// agent, then by profile name.
func TestNewReportsTheSameBadProfileEveryTime(t *testing.T) {
	agents := fixtureAgents(t)
	pi, claude := *agents["pi"], *agents["claude"]
	bad := func(svc service.Name) agent.Profile {
		return profile(t, agent.WithoutModelResolution(), agent.WithNetwork(network.Host()), agent.WithServices(svc))
	}
	pi.Profiles = map[string]agent.Profile{"zz": bad("pi-zz"), "aa": bad("pi-aa"), "mm": bad("pi-mm")}
	claude.Profiles = map[string]agent.Profile{"aa": bad("claude-aa")}
	agents["pi"], agents["claude"] = &pi, &claude
	for range 20 {
		_, err := planner.NewForTest(okLookPath, nil, stateAssets(), agents, fixtureServer())
		if err == nil || !strings.Contains(err.Error(), "claude/aa") || !strings.Contains(err.Error(), `"claude-aa"`) {
			t.Fatalf("err = %v, want claude/aa's service", err)
		}
	}
}

// Under the services mode the firewall allows exactly the profile's
// services, in declaration order, and nothing when it has none.
func TestPlanGrantsExactlyTheProfilesServices(t *testing.T) {
	for name, tt := range map[string]struct {
		opts []agent.ProfileOption
		want []container.Port
	}{
		"models and their service":   {[]agent.ProfileOption{piModels, agent.WithServices(ollama.ServiceName)}, []container.Port{fakePort}},
		"no services: deny all":      {[]agent.ProfileOption{agent.WithoutModelResolution()}, []container.Port{}},
		"extra then ollama, ordered": {[]agent.ProfileOption{piModels, agent.WithServices(extra.name, ollama.ServiceName)}, []container.Port{container.Port(extra.port), fakePort}},
		"extra only":                 {[]agent.ProfileOption{agent.WithoutModelResolution(), agent.WithServices(extra.name)}, []container.Port{container.Port(extra.port)}},
	} {
		t.Run(name, func(t *testing.T) {
			stateEnv(t)
			agents := withPiDefault(t, append(tt.opts, agent.WithNetwork(network.Services()))...)
			pl, err := newPlanner(t, okLookPath, nil, stateAssets(), agents, fixtureServer(), extra).
				Plan(t.Context(), planner.RunRequest{Folder: folderIn(t), Agent: "pi"})
			if err != nil {
				t.Fatalf("Plan: %v", err)
			}
			want := container.Net{Network: container.HostOnlyNetwork(), Egress: tt.want}
			if !reflect.DeepEqual(pl.Spec.Net, want) {
				t.Errorf("net = %+v, want %+v", pl.Spec.Net, want)
			}
			if !pl.Access.Confined() {
				t.Error("Access is not confined under the services mode")
			}
		})
	}
}

// Under host and open there is no firewall, but the catalog is still
// written at the address the container reaches the host by.
func TestPlanHostAndOpenHaveNoFirewall(t *testing.T) {
	for _, mode := range []network.Mode{network.Host(), network.Open()} {
		t.Run(mode.String(), func(t *testing.T) {
			stateEnv(t)
			agents := withPiDefault(t, piModels, agent.WithNetwork(mode), agent.WithServices(ollama.ServiceName))
			pl, err := newPlanner(t, okLookPath, nil, stateAssets(), agents, fixtureServer()).
				Plan(t.Context(), planner.RunRequest{Folder: folderIn(t), Agent: "pi"})
			if err != nil {
				t.Fatalf("Plan: %v", err)
			}
			if pl.Spec.Net.Egress != nil || pl.Access.Confined() {
				t.Errorf("egress = %#v, confined = %v; want no firewall", pl.Spec.Net.Egress, pl.Access.Confined())
			}
			if pl.RunLogDir != "" {
				t.Errorf("RunLogDir = %q, want none without a firewall", pl.RunLogDir)
			}
			if got := baseURL(t, pl); got.Hostname() != pl.Spec.Host.Alias {
				t.Errorf("baseUrl %s, want it on %s", got, pl.Spec.Host.Alias)
			}
		})
	}
}

// One source per service: the port the firewall allows, the agent's
// endpoint and the catalog's own port agree, under the one host alias, on
// a port no constant could supply.
func TestPlanWiresTheCatalogFromOneSource(t *testing.T) {
	stateEnv(t)
	catalog := fixtureServer()
	pl, err := newPlanner(t, okLookPath, nil, stateAssets(), fixtureAgents(t), catalog).
		Plan(t.Context(), planner.RunRequest{Folder: folderIn(t), Agent: "pi"})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	u := baseURL(t, pl)
	if u.String() != catalog.OpenAIURL(pl.Spec.Host.Alias) {
		t.Errorf("baseUrl = %s, want the catalog's %s", u, catalog.OpenAIURL(pl.Spec.Host.Alias))
	}
	if u.Hostname() != container.Host().Alias || pl.Spec.Host != container.Host() {
		t.Errorf("baseUrl host %q, spec host %+v; want both %+v", u.Hostname(), pl.Spec.Host, container.Host())
	}
	port := strconv.Itoa(catalog.Port())
	if u.Port() != port || len(pl.Spec.Net.Egress) != 1 || strconv.Itoa(int(pl.Spec.Net.Egress[0])) != port {
		t.Errorf("baseUrl port %s, egress %v; want both the catalog's %s", u.Port(), pl.Spec.Net.Egress, port)
	}
}

// baseURL is the Ollama provider's baseUrl in the run's models.json.
func baseURL(t *testing.T, pl planner.Planned) *url.URL {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(pl.StateDir, "agent", "models.json"))
	if err != nil {
		t.Fatalf("models.json: %v", err)
	}
	var file struct {
		Providers map[string]struct {
			BaseURL string `json:"baseUrl"`
		} `json:"providers"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatalf("models.json: %v", err)
	}
	prov, ok := file.Providers["ollama"]
	if !ok {
		t.Fatalf("models.json has no ollama provider: %s", data)
	}
	u, err := url.Parse(prov.BaseURL)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// A nil catalog, even a typed one (a failed constructor's nil *Client), fails
// New instead of panicking on the first run.
func TestNewRefusesANilService(t *testing.T) {
	for name, catalog := range map[string]service.Service{
		"nil":       nil,
		"typed nil": (*ollama.Client)(nil),
	} {
		if _, err := planner.NewForTest(okLookPath, nil, stateAssets(), fixtureAgents(t), catalog); err == nil {
			t.Errorf("%s: NewForTest succeeded, want an error", name)
		}
	}
}

// Model resolution uses the service each profile says its models come from,
// found among the host services: one that can't serve models stops isolate
// at startup, naming the first such profile (agent, then profile, name
// order).
func TestNewRefusesAModelServiceThatCannotServeModels(t *testing.T) {
	_, err := planner.NewForTest(okLookPath, nil, stateAssets(), fixtureAgents(t), extraService{ollama.ServiceName, 11434})
	if err == nil || !strings.Contains(err.Error(), "pi/ablated") || !strings.Contains(err.Error(), "models") {
		t.Fatalf("err = %v, want pi/ablated refused for a model service that can't serve models", err)
	}
}

// The planner has no service of its own for models: a service under
// Ollama's name that no profile takes models from is just a service.
func TestNewIgnoresServiceNamesNoProfileTakesModelsFrom(t *testing.T) {
	claudeOnly := fixtureAgents(t)
	delete(claudeOnly, "pi")
	if _, err := planner.NewForTest(okLookPath, nil, stateAssets(), claudeOnly, extraService{ollama.ServiceName, 11434}); err != nil {
		t.Fatalf("NewForTest: %v", err)
	}
}

// Without an Ollama service, isolate runs only if no profile resolves
// models: one that does names Ollama among its services.
func TestNewWithoutOllama(t *testing.T) {
	claudeOnly := fixtureAgents(t)
	delete(claudeOnly, "pi")
	if _, err := planner.NewForTest(okLookPath, nil, stateAssets(), claudeOnly); err != nil {
		t.Errorf("claude only, no services: %v", err)
	}
	_, err := planner.NewForTest(okLookPath, nil, stateAssets(), fixtureAgents(t), extra)
	if err == nil || !strings.Contains(err.Error(), `"ollama"`) {
		t.Errorf("err = %v, want pi's profiles refused for naming ollama", err)
	}
}
