// Package network decides what a run may reach over the network: each mode,
// and the access it grants a run that needs some host services. It speaks
// container's vocabulary but never edits a spec or knows the host's address.
package network

import (
	"strconv"
	"strings"

	"github.com/dklassen/isolate/internal/container"
	"github.com/dklassen/isolate/internal/service"
)

// Mode is what a run may reach over the network. Only Services, Host and
// Open build one; their fields are the one definition of what each permits.
type Mode struct {
	name    string
	network container.Network
	// unconfined: no firewall, so the run reaches more than its granted
	// services. False in the zero Mode, which fails closed like the zero
	// container.Network: host only, firewalled to what it grants.
	unconfined bool
}

// Services is the host only, no internet, firewalled to the services a run
// is granted.
func Services() Mode {
	return Mode{name: "services", network: container.HostOnlyNetwork()}
}

// Host is the host only, no internet: any host port.
func Host() Mode { return Mode{name: "host", network: container.HostOnlyNetwork(), unconfined: true} }

// Open is the runtime's default network: internet and any host port.
func Open() Mode { return Mode{name: "open", network: container.DefaultNetwork(), unconfined: true} }

// String is the mode's name.
func (m Mode) String() string { return m.name }

// Grant is what m gives a run that needs svcs. Every mode reaches the host
// today, so it can't fail; an error arrives with the first mode that can't
// reach a service.
func (m Mode) Grant(svcs []service.Service) Access {
	return Access{mode: m, grants: append([]service.Service(nil), svcs...)}
}

// Access is what a run may reach. Only Mode.Grant builds one.
type Access struct {
	mode   Mode
	grants []service.Service
}

// Mode is the mode that granted a.
func (a Access) Mode() Mode { return a.mode }

// Reaches reports whether the run can reach s: always under a mode that
// isn't confined, only a granted service under one that is.
func (a Access) Reaches(s service.Service) bool {
	if a.mode.unconfined {
		return true
	}
	for _, g := range a.grants {
		if g.Name() == s.Name() {
			return true
		}
	}
	return false
}

// Confined reports whether the run reaches exactly its granted services and
// nothing else (no other host port, no internet); also whether it has a
// firewall, and so a firewall log.
func (a Access) Confined() bool { return !a.mode.unconfined }

// Net is the access as the runtime applies it: a confined run's firewall
// allows its services' ports, in grant order, and with none denies all.
func (a Access) Net() container.Net {
	net := container.Net{Network: a.mode.network}
	if !a.mode.unconfined {
		net.Egress = make([]container.Port, len(a.grants))
		for i, s := range a.grants {
			net.Egress[i] = container.Port(s.Port())
		}
	}
	return net
}

// Describe says what the run reaches, for the banner.
func (a Access) Describe() string {
	var d string
	switch {
	case !a.mode.unconfined && len(a.grants) == 0:
		return a.mode.name + ": host only, no internet, firewall denies all"
	case !a.mode.unconfined:
		return a.mode.name + ": host only, no internet, firewalled to " + a.services()
	case a.mode.network == container.DefaultNetwork():
		d = a.mode.name + ": internet and any host port"
	default:
		d = a.mode.name + ": any host port, no internet"
	}
	if len(a.grants) > 0 {
		d += "; services " + a.services()
	}
	return d
}

// services lists the granted services with their ports.
func (a Access) services() string {
	parts := make([]string, len(a.grants))
	for i, s := range a.grants {
		parts[i] = string(s.Name()) + " (tcp/" + strconv.Itoa(s.Port()) + ")"
	}
	return strings.Join(parts, ", ")
}
