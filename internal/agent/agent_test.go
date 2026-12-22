package agent

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/dklassen/isolate/internal/network"
	"github.com/dklassen/isolate/internal/ollama"
	"github.com/dklassen/isolate/internal/service"
)

// fixture is a registry of two agents, independent of isolate's own.
var fixture = Harnesses{"a": {Name: "a"}, "b": {Name: "b"}}

func TestLookupAgent(t *testing.T) {
	for name := range fixture {
		t.Run(name, func(t *testing.T) {
			agent, err := fixture.Lookup(name)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if agent.Name != name {
				t.Fatalf("agent.Name = %q, want %q", agent.Name, name)
			}
		})
	}
}

func TestLookupAgentUnknown(t *testing.T) {
	_, err := fixture.Lookup("bogus")
	if !errors.Is(err, errUnknownAgent) {
		t.Fatalf("err = %v, want %v", err, errUnknownAgent)
	}
	// The known list must be derived from the registry, not hardcoded: every
	// registered agent has to appear in the failure message for the hint to
	// stay true.
	for name := range fixture {
		if !strings.Contains(err.Error(), name) {
			t.Fatalf("Lookup(bogus) error %q does not mention registered agent %q", err.Error(), name)
		}
	}
}

// A profile's settings are what its options say; it must name its network
// mode, writes no isolate instructions unless asked, and resolves models
// with an empty allowlist unless told otherwise; a later option of the same
// kind wins.
func TestNewProfile(t *testing.T) {
	type settings struct {
		// defaultModel is the Ollama model the run starts with.
		defaultModel string
		network      network.Mode
		shared       bool
		// skipsModels: the profile opted out of model resolution; by
		// default a profile resolves its models, and allows none unless
		// WithModels lists them.
		skipsModels bool
	}
	tests := []struct {
		name string
		opts []ProfileOption
		want settings
	}{{
		name: "network only",
		opts: []ProfileOption{WithNetwork(network.Host())},
		want: settings{network: network.Host()},
	}, {
		name: "shared instructions",
		opts: []ProfileOption{WithNetwork(network.Services()), WithSharedInstructions()},
		want: settings{network: network.Services(), shared: true},
	}, {
		name: "all",
		opts: []ProfileOption{WithModels(Default(ollama.Named("a:1"))), WithNetwork(network.Services()), WithSharedInstructions()},
		want: settings{defaultModel: "a:1", network: network.Services(), shared: true},
	}, {
		name: "without model resolution",
		opts: []ProfileOption{WithoutModelResolution(), WithNetwork(network.Open())},
		want: settings{network: network.Open(), skipsModels: true},
	}, {
		name: "the last of a kind wins",
		opts: []ProfileOption{WithNetwork(network.Open()), WithNetwork(network.Host())},
		want: settings{network: network.Host()},
	}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := NewProfile(tt.opts...)
			if err != nil {
				t.Fatalf("NewProfile: %v", err)
			}
			if got := (settings{p.DefaultModel(), p.Network(), p.SharedInstructions(), !p.ResolvesModels()}); got != tt.want {
				t.Errorf("NewProfile() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// No profile silently gets a network mode: it must say which.
func TestNewProfileNeedsANetwork(t *testing.T) {
	for name, opts := range map[string][]ProfileOption{
		"no options":    nil,
		"other options": {WithSharedInstructions(), WithModels(Default(ollama.Named("a:1")))},
	} {
		if _, err := NewProfile(opts...); !errors.Is(err, errNoNetwork) {
			t.Errorf("%s: err = %v, want errNoNetwork", name, err)
		}
	}
}

// An option's own error wins over the missing network: it is the one to fix
// first.
func TestNewProfileReportsOptionErrorsFirst(t *testing.T) {
	if _, err := NewProfile(WithModels()); !errors.Is(err, errDefaultModel) {
		t.Errorf("err = %v, want errDefaultModel", err)
	}
}

// A profile's services: Ollama when it resolves models, then the ones it
// names, each once, in declaration order.
func TestProfileServices(t *testing.T) {
	const other service.Name = "other"
	models := WithModels(Default(ollama.Named("a:1")))
	for name, tt := range map[string]struct {
		opts []ProfileOption
		want []service.Name
	}{
		"with models":                {[]ProfileOption{models}, []service.Name{ollama.ServiceName}},
		"without model resolution":   {[]ProfileOption{WithoutModelResolution()}, nil},
		"models and named, deduped":  {[]ProfileOption{models, WithServices(ollama.ServiceName, other)}, []service.Name{ollama.ServiceName, other}},
		"named only":                 {[]ProfileOption{WithoutModelResolution(), WithServices(other, other)}, []service.Name{other}},
		"named before models":        {[]ProfileOption{WithServices(other), models}, []service.Name{ollama.ServiceName, other}},
		"resolves models by default": {nil, []service.Name{ollama.ServiceName}},
	} {
		t.Run(name, func(t *testing.T) {
			p, err := NewProfile(append(tt.opts, WithNetwork(network.Services()))...)
			if err != nil {
				t.Fatalf("NewProfile: %v", err)
			}
			if got := p.Services(); !slices.Equal(got, tt.want) {
				t.Errorf("Services() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestHarnessesAllIsInNameOrder(t *testing.T) {
	reg := Harnesses{"c": {Name: "c"}, "a": {Name: "a"}, "b": {Name: "b"}}
	var got []string
	for _, h := range reg.All() {
		got = append(got, h.Name)
	}
	if want := []string{"a", "b", "c"}; !slices.Equal(got, want) {
		t.Errorf("All() = %q, want %q", got, want)
	}
}

// The allowlist is every listed rule, the default included, in the order
// given.
func TestWithModelsKeepsOrder(t *testing.T) {
	p, err := NewProfile(WithModels(ollama.Named("a:1"), Default(ollama.Pinned("b:2", "bb")), ollama.Named("c:3")), WithNetwork(network.Services()))
	if err != nil {
		t.Fatalf("NewProfile: %v", err)
	}
	want := []ollama.Rule{ollama.Named("a:1"), ollama.Pinned("b:2", "bb"), ollama.Named("c:3")}
	if !reflect.DeepEqual(p.Models(), want) {
		t.Errorf("Models() = %v, want %v", p.Models(), want)
	}
}

// Exactly one listed model is the default, wherever it is listed: none or two
// is an error, returned when the profile is built.
func TestWithModelsNeedsExactlyOneDefault(t *testing.T) {
	tests := []struct {
		name    string
		entries []Entry
		want    string // the profile's default model
		wantErr error
	}{{
		name:    "the only model, marked",
		entries: []Entry{Default(ollama.Named("a:1"))},
		want:    "a:1",
	}, {
		name:    "one marked, listed first",
		entries: []Entry{Default(ollama.Pinned("a:1", "aa")), ollama.Named("b:2")},
		want:    "a:1",
	}, {
		name:    "one marked, listed last",
		entries: []Entry{ollama.Named("a:1"), Default(ollama.Named("b:2"))},
		want:    "b:2",
	}, {
		name:    "no models",
		entries: nil,
		wantErr: errDefaultModel,
	}, {
		name:    "none marked",
		entries: []Entry{ollama.Named("a:1"), ollama.Named("b:2")},
		wantErr: errDefaultModel,
	}, {
		name:    "two marked",
		entries: []Entry{Default(ollama.Named("a:1")), Default(ollama.Named("b:2"))},
		wantErr: errDefaultModel,
	}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := NewProfile(WithModels(tt.entries...), WithNetwork(network.Services()))
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("NewProfile() err = %v, wantErr %v", err, tt.wantErr)
			}
			if got := p.DefaultModel(); got != tt.want {
				t.Errorf("DefaultModel() = %q, want %q", got, tt.want)
			}
		})
	}
}

// With several broken profiles, the one reported is always the first by
// name, not whichever a map range yields.
func TestProfilesReportsTheSameBrokenProfileEveryTime(t *testing.T) {
	opts := map[string][]ProfileOption{"zz": nil, "aa": nil, "mm": nil, "ok": {WithNetwork(network.Open())}}
	for range 20 {
		_, err := profiles(opts)
		if err == nil || !strings.Contains(err.Error(), `profile "aa"`) {
			t.Fatalf("err = %v, want profile \"aa\" reported", err)
		}
	}
}

// A profile that resolves models says which host service they come from, so
// no one else has to know: Ollama for WithModels (and by default), none
// without model resolution.
func TestProfileModelService(t *testing.T) {
	for name, tt := range map[string]struct {
		opts   []ProfileOption
		want   service.Name
		wantOK bool
	}{
		"with models":              {[]ProfileOption{WithModels(Default(ollama.Named("a:1")))}, ollama.ServiceName, true},
		"resolves by default":      {nil, ollama.ServiceName, true},
		"without model resolution": {[]ProfileOption{WithoutModelResolution()}, "", false},
	} {
		t.Run(name, func(t *testing.T) {
			p, err := NewProfile(append(tt.opts, WithNetwork(network.Services()))...)
			if err != nil {
				t.Fatalf("NewProfile: %v", err)
			}
			if got, ok := p.ModelService(); got != tt.want || ok != tt.wantOK {
				t.Errorf("ModelService() = %q, %v; want %q, %v", got, ok, tt.want, tt.wantOK)
			}
		})
	}
}
