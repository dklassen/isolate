package container

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// hostOnlyNetwork is opaque spec data for these tests: the container
// package passes a network name through verbatim and never interprets it.
// The production constant lives with the network modes, which this package
// must not import.
const hostOnlyNetwork = "isolate-host-only"

func TestImageListContains(t *testing.T) {
	// ImageRef's name without the tag; checkImage and this test both
	// parameterize against the same constant, so pin the tag logic here
	// against a fixed reference.
	name, _, _ := strings.Cut(ImageRef, ":")

	tests := []struct {
		name     string
		list     string
		contains bool
	}{{
		name:     "exact name:tag among other images",
		list:     "foo:latest\n" + ImageRef + "\nnode:20\n",
		contains: true,
	}, {
		name:     "bare name line when the list omits tags",
		list:     name + "\n",
		contains: true,
	}, {
		name:     "line is trimmed before matching",
		list:     "   " + ImageRef + "  \n",
		contains: true,
	}, {
		name: "stale tag does not satisfy",
		list: name + ":0.0.1\n",
	}, {
		name: "unrelated image with the same tag does not satisfy",
		list: "other-agents:0.1.0\n",
	}, {
		name: "longer repo sharing the name does not satisfy",
		list: name + "-extra\n",
	}, {
		name: "empty list does not satisfy",
		list: "",
	}, {
		name: "whitespace-only list does not satisfy",
		list: "\n\n",
	}}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := imageListContains(tt.list, ImageRef)
			if got != tt.contains {
				t.Fatalf("imageListContains(%q, %q) = %v, want %v", tt.list, ImageRef, got, tt.contains)
			}
		})
	}
}

func TestNetworkListContains(t *testing.T) {
	tests := []struct {
		name     string
		list     string
		contains bool
	}{{
		name:     "listed among others",
		list:     "default\n" + hostOnlyNetwork + "\n",
		contains: true,
	}, {
		name:     "line is trimmed before matching",
		list:     "  " + hostOnlyNetwork + " \n",
		contains: true,
	}, {
		name: "longer name sharing the prefix does not satisfy",
		list: "default\n" + hostOnlyNetwork + "-old\n",
	}, {
		name: "empty list does not satisfy",
	}}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := networkListContains(tt.list, hostOnlyNetwork); got != tt.contains {
				t.Fatalf("networkListContains(%q, %q) = %v, want %v", tt.list, hostOnlyNetwork, got, tt.contains)
			}
		})
	}
}

// resolverFile is what `container system dns create domain --localhost ip`
// writes, with ip "" for a domain created without --localhost.
func resolverFile(domain, ip string) string {
	options := ""
	if ip != "" {
		options = "options localhost:" + ip
	}
	return "domain " + domain + "\nsearch " + domain + "\nnameserver 127.0.0.1\nport 1053\n" + options
}

func TestResolverLocalhost(t *testing.T) {
	if got := resolverLocalhost(resolverFile(HostAlias, HostAliasIP)); got != HostAliasIP {
		t.Fatalf("resolverLocalhost() = %q, want %q", got, HostAliasIP)
	}
	if got := resolverLocalhost(resolverFile(HostAlias, "")); got != "" {
		t.Fatalf("resolverLocalhost() without --localhost = %q, want \"\"", got)
	}
}

func TestCheckHostAlias(t *testing.T) {
	// registered writes the resolver file `container system dns create`
	// would for HostAlias into a fresh resolver directory.
	registered := func(t *testing.T, ip string) appleRuntime {
		t.Helper()
		a := appleRuntime{resolverPrefix: t.TempDir() + "/"}
		if err := os.WriteFile(a.resolverPrefix+HostAlias, []byte(resolverFile(HostAlias, ip)), 0o600); err != nil {
			t.Fatal(err)
		}
		return a
	}

	t.Run("registered with the container's address passes", func(t *testing.T) {
		if err := registered(t, HostAliasIP).checkHostAlias(HostAlias, HostAliasIP); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("not registered fails", func(t *testing.T) {
		a := appleRuntime{resolverPrefix: t.TempDir() + "/"}
		if err := a.checkHostAlias(HostAlias, HostAliasIP); err == nil {
			t.Fatal("expected error, got nil")
		}
	})

	t.Run("registered with another address fails", func(t *testing.T) {
		if err := registered(t, "198.51.100.1").checkHostAlias(HostAlias, HostAliasIP); err == nil {
			t.Fatal("expected error, got nil")
		}
	})

	t.Run("registered without --localhost fails", func(t *testing.T) {
		if err := registered(t, "").checkHostAlias(HostAlias, HostAliasIP); err == nil {
			t.Fatal("expected error, got nil")
		}
	})

	t.Run("unreadable resolver fails", func(t *testing.T) {
		a := appleRuntime{resolverPrefix: t.TempDir() + "/"}
		if err := os.Mkdir(a.resolverPrefix+HostAlias, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := a.checkHostAlias(HostAlias, HostAliasIP); err == nil {
			t.Fatal("expected error, got nil")
		}
	})
}

func TestAppleRuntimeRunArgs(t *testing.T) {
	tests := []struct {
		name string
		c    Spec
		want []string
	}{{
		name: "minimal container without a terminal",
		c:    Spec{Image: ImageRef},
		want: []string{"run", "--rm", "-i", ImageRef},
	}, {
		name: "every field",
		c: Spec{
			Image:    ImageRef,
			Network:  hostOnlyNetwork,
			Caps:     []string{"NET_ADMIN"},
			Env:      []string{"A=1"},
			EnvFiles: []string{"/secrets.env"},
			Mounts:   []Mount{{Host: "/src", Target: "/workspace"}, {Host: "/cfg", Target: "/home/agent/.pi"}},
			Memory:   "4g",
			TTY:      true,
			Command:  []string{"pi", "--model", "m"},
		},
		want: []string{
			"run", "--rm", "-it",
			"-v", "/src:/workspace", "-v", "/cfg:/home/agent/.pi",
			"--network", hostOnlyNetwork,
			"--cap-add", "NET_ADMIN",
			"--env", "A=1",
			"--env-file", "/secrets.env",
			"--memory", "4g",
			ImageRef, "pi", "--model", "m",
		},
	}}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := (appleRuntime{}).runArgs(tt.c); !slices.Equal(got, tt.want) {
				t.Fatalf("runArgs() = %v, want %v", got, tt.want)
			}
		})
	}
}
