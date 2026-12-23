// Package service is the host services a run's container may reach: what
// every one of them has in common, and the set of them a run knows.
package service

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
)

var (
	// ErrUnknownService is a name no service in a Set has.
	ErrUnknownService = errors.New("unknown host service")
	errInvalid        = errors.New("invalid host service")
	errDuplicate      = errors.New("duplicate host service")
)

// maxPort is the highest TCP port.
const maxPort = 65535

// Name identifies a host service; each service package declares its own
// (e.g. ollama.ServiceName) so profiles never spell one as a literal.
type Name string

// Service is a server on the host a run's container may reach. A service's
// own type implements it, e.g. ollama.Client: the thing isolate talks to is
// the service, so nothing holds a copy of its address that could drift.
// Each implementation validates its own configuration when built.
type Service interface {
	// Name is the service's name among host services.
	Name() Name
	// Port is the TCP port the container reaches it on through the host
	// alias, and the one the firewall allows.
	Port() int
}

// Set is a run's known services, by name. Build one with NewSet.
type Set struct {
	byName map[Name]Service
}

// NewSet refuses a nil Service, an empty name, a port outside 1..65535, two
// services with one name, or two on one port (the firewall could not tell
// them apart).
func NewSet(svcs ...Service) (Set, error) {
	byName := make(map[Name]Service, len(svcs))
	byPort := make(map[int]Name, len(svcs))
	for i, s := range svcs {
		if isNil(s) {
			return Set{}, fmt.Errorf("%w: #%d is nil", errInvalid, i+1)
		}
		name, port := s.Name(), s.Port()
		if name == "" {
			return Set{}, fmt.Errorf("%w: #%d has no name", errInvalid, i+1)
		}
		if port < 1 || port > maxPort {
			return Set{}, fmt.Errorf("%w %q: port %d is outside 1..%d", errInvalid, name, port, maxPort)
		}
		if _, ok := byName[name]; ok {
			return Set{}, fmt.Errorf("%w: two services are named %q", errDuplicate, name)
		}
		if other, ok := byPort[port]; ok {
			return Set{}, fmt.Errorf("%w: %q and %q are both on port %d", errDuplicate, other, name, port)
		}
		byName[name], byPort[port] = s, name
	}
	return Set{byName: byName}, nil
}

// Lookup returns the services named, in order, or an error naming the first
// unknown one and listing the known names (ErrUnknownService).
func (s Set) Lookup(names ...Name) ([]Service, error) {
	svcs := make([]Service, len(names))
	for i, n := range names {
		svc, ok := s.byName[n]
		if !ok {
			return nil, fmt.Errorf("%w %q (known: %s)", ErrUnknownService, n, s.known())
		}
		svcs[i] = svc
	}
	return svcs, nil
}

// known lists the set's names, sorted.
func (s Set) known() string {
	names := make([]string, 0, len(s.byName))
	for n := range s.byName {
		names = append(names, string(n))
	}
	slices.Sort(names)
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

// isNil reports whether s is nil, including a typed nil: a nil *T (or other
// nil-able value) in a Service compares unequal to nil, and calling its
// methods would panic instead of being refused.
func isNil(s Service) bool {
	if s == nil {
		return true
	}
	v := reflect.ValueOf(s)
	nilable := []reflect.Kind{reflect.Pointer, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan, reflect.Interface}
	return slices.Contains(nilable, v.Kind()) && v.IsNil()
}
