package agent

import (
	"errors"
	"strings"
	"testing"
)

func TestLookupAgent(t *testing.T) {
	for name := range agents {
		t.Run(name, func(t *testing.T) {
			agent, err := Lookup(name)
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
	_, err := Lookup("bogus")
	if !errors.Is(err, errUnknownAgent) {
		t.Fatalf("err = %v, want %v", err, errUnknownAgent)
	}
	// The known list must be derived from the registry, not hardcoded: any
	// agent in agents[] has to appear in the failure message for the hint to
	// stay true.
	for name := range agents {
		if !strings.Contains(err.Error(), name) {
			t.Fatalf("lookupAgent(bogus) error %q does not mention registered agent %q", err.Error(), name)
		}
	}
}
