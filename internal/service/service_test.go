package service_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/dklassen/isolate/internal/service"
)

// fake is a host service with a fixed name and port.
type fake struct {
	name service.Name
	port int
}

func (f fake) Name() service.Name { return f.name }
func (f fake) Port() int          { return f.port }

func TestNewSetRejectsInvalidServices(t *testing.T) {
	for name, svcs := range map[string][]service.Service{
		"nil service":    {nil},
		"empty name":     {fake{"", 80}},
		"port 0":         {fake{"a", 0}},
		"port -1":        {fake{"a", -1}},
		"port 65536":     {fake{"a", 65536}},
		"duplicate name": {fake{"a", 80}, fake{"a", 81}},
		"duplicate port": {fake{"a", 80}, fake{"b", 80}},
	} {
		if _, err := service.NewSet(svcs...); err == nil {
			t.Errorf("%s: NewSet succeeded, want an error", name)
		}
	}
}

func TestNewSetAcceptsValidServices(t *testing.T) {
	for name, svcs := range map[string][]service.Service{
		"empty":      nil,
		"port 1":     {fake{"a", 1}},
		"port 65535": {fake{"a", 65535}},
		"two":        {fake{"a", 80}, fake{"b", 81}},
	} {
		if _, err := service.NewSet(svcs...); err != nil {
			t.Errorf("%s: NewSet: %v", name, err)
		}
	}
}

func TestLookupReturnsServicesInOrderAsked(t *testing.T) {
	a, b := fake{"a", 80}, fake{"b", 81}
	set, err := service.NewSet(a, b)
	if err != nil {
		t.Fatal(err)
	}
	got, err := set.Lookup("b", "a")
	if err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	if len(got) != 2 || got[0] != service.Service(b) || got[1] != service.Service(a) {
		t.Errorf("Lookup(b, a) = %v, want [b a]", got)
	}
	if none, err := set.Lookup(); err != nil || len(none) != 0 {
		t.Errorf("Lookup() = %v, %v; want none", none, err)
	}
}

func TestLookupRefusesAnUnknownName(t *testing.T) {
	set, err := service.NewSet(fake{"b", 81}, fake{"a", 80})
	if err != nil {
		t.Fatal(err)
	}
	_, err = set.Lookup("a", "nope")
	if !errors.Is(err, service.ErrUnknownService) {
		t.Fatalf("err = %v, want ErrUnknownService", err)
	}
	if !strings.Contains(err.Error(), `"nope"`) || !strings.Contains(err.Error(), "known: a, b") {
		t.Errorf("err = %q, want it to name %q and list the known services", err, "nope")
	}
}

// pointerService is a service implemented on a pointer, like ollama.Client.
type pointerService struct{ port int }

func (p *pointerService) Name() service.Name { return "pointer" }
func (p *pointerService) Port() int          { return p.port }

// A typed nil (a constructor's nil *T in a Service) is refused like a nil
// Service, not called.
func TestNewSetRejectsATypedNil(t *testing.T) {
	if _, err := service.NewSet((*pointerService)(nil)); err == nil {
		t.Fatal("NewSet succeeded, want an error")
	}
	if _, err := service.NewSet(&pointerService{port: 80}); err != nil {
		t.Fatalf("NewSet(non-nil pointer): %v", err)
	}
}
