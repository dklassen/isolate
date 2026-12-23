package container

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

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
		list:     "default\n" + hostOnlyNetworkName + "\n",
		contains: true,
	}, {
		name:     "line is trimmed before matching",
		list:     "  " + hostOnlyNetworkName + " \n",
		contains: true,
	}, {
		name: "longer name sharing the prefix does not satisfy",
		list: "default\n" + hostOnlyNetworkName + "-old\n",
	}, {
		name: "empty list does not satisfy",
	}}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := networkListContains(tt.list, hostOnlyNetworkName); got != tt.contains {
				t.Fatalf("networkListContains(%q, %q) = %v, want %v", tt.list, hostOnlyNetworkName, got, tt.contains)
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
	if got := resolverLocalhost(resolverFile(Host().Alias, Host().IP)); got != Host().IP {
		t.Fatalf("resolverLocalhost() = %q, want %q", got, Host().IP)
	}
	if got := resolverLocalhost(resolverFile(Host().Alias, "")); got != "" {
		t.Fatalf("resolverLocalhost() without --localhost = %q, want \"\"", got)
	}
}

func TestCheckHostAlias(t *testing.T) {
	// registered writes the resolver file `container system dns create`
	// would for Host().Alias into a fresh resolver directory.
	registered := func(t *testing.T, ip string) appleRuntime {
		t.Helper()
		a := appleRuntime{resolverPrefix: t.TempDir() + "/"}
		if err := os.WriteFile(a.resolverPrefix+Host().Alias, []byte(resolverFile(Host().Alias, ip)), 0o600); err != nil {
			t.Fatal(err)
		}
		return a
	}

	t.Run("registered with the container's address passes", func(t *testing.T) {
		if err := registered(t, Host().IP).checkHostAlias(Host().Alias, Host().IP); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("not registered fails", func(t *testing.T) {
		a := appleRuntime{resolverPrefix: t.TempDir() + "/"}
		if err := a.checkHostAlias(Host().Alias, Host().IP); err == nil {
			t.Fatal("expected error, got nil")
		}
	})

	t.Run("registered with another address fails", func(t *testing.T) {
		if err := registered(t, "198.51.100.1").checkHostAlias(Host().Alias, Host().IP); err == nil {
			t.Fatal("expected error, got nil")
		}
	})

	t.Run("registered without --localhost fails", func(t *testing.T) {
		if err := registered(t, "").checkHostAlias(Host().Alias, Host().IP); err == nil {
			t.Fatal("expected error, got nil")
		}
	})

	t.Run("unreadable resolver fails", func(t *testing.T) {
		a := appleRuntime{resolverPrefix: t.TempDir() + "/"}
		if err := os.Mkdir(a.resolverPrefix+Host().Alias, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := a.checkHostAlias(Host().Alias, Host().IP); err == nil {
			t.Fatal("expected error, got nil")
		}
	})
}

func TestAppleRuntimeRunArgs(t *testing.T) {
	host := Host()
	entry := func(port string) string { return "tcp:" + host.Alias + "=" + host.IP + ":" + port }
	tests := []struct {
		name string
		c    Spec
		want []string
	}{{
		name: "minimal container without a terminal: the zero Net is host only",
		c:    Spec{Image: ImageRef},
		want: []string{"run", "--rm", "-i", "--network", hostOnlyNetworkName, ImageRef},
	}, {
		name: "the default network takes no --network",
		c:    Spec{Image: ImageRef, Net: Net{Network: DefaultNetwork()}},
		want: []string{"run", "--rm", "-i", ImageRef},
	}, {
		name: "every field",
		c: Spec{
			Image:    ImageRef,
			Host:     host,
			Net:      Net{Network: HostOnlyNetwork(), Egress: []Port{11434, 8080}},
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
			"--network", hostOnlyNetworkName,
			"--cap-add", "NET_ADMIN",
			"--env", "ISOLATE_EGRESS=" + entry("11434") + " " + entry("8080"),
			"--env", "A=1",
			"--env-file", "/secrets.env",
			"--memory", "4g",
			ImageRef, "pi", "--model", "m",
		},
	}, {
		name: "empty egress denies all",
		c:    Spec{Image: ImageRef, Host: host, Net: Net{Egress: []Port{}}},
		want: []string{"run", "--rm", "-i", "--network", hostOnlyNetworkName, "--cap-add", "NET_ADMIN", "--env", "ISOLATE_EGRESS=", ImageRef},
	}, {
		name: "nil egress installs no firewall",
		c:    Spec{Image: ImageRef, Host: host, Net: Net{Network: HostOnlyNetwork()}},
		want: []string{"run", "--rm", "-i", "--network", hostOnlyNetworkName, ImageRef},
	}}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := runArgs(tt.c)
			if err != nil {
				t.Fatalf("runArgs: %v", err)
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("runArgs() = %v, want %v", got, tt.want)
			}
		})
	}
}

// Only Net sets the firewall, and only on a network it can confine: the
// runtime refuses anything else before running anything.
func TestAppleRuntimeRefusesFirewallBypasses(t *testing.T) {
	for name, spec := range map[string]Spec{
		"env sets ISOLATE_EGRESS":      {Image: ImageRef, Host: Host(), Env: []string{"ISOLATE_EGRESS=tcp:x=1.2.3.4:22"}},
		"env names ISOLATE_EGRESS":     {Image: ImageRef, Host: Host(), Env: []string{"ISOLATE_EGRESS"}},
		"firewall on default network":  {Image: ImageRef, Host: Host(), Net: Net{Network: DefaultNetwork(), Egress: []Port{11434}}},
		"firewall without a host addr": {Image: ImageRef, Net: Net{Egress: []Port{11434}}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := runArgs(spec); !errors.Is(err, errBypass) {
				t.Errorf("runArgs: err = %v, want errBypass", err)
			}
			// bin is a path that can't run: a refusal must come first.
			r := appleRuntime{bin: filepath.Join(t.TempDir(), "no-container")}
			if err := r.Check(t.Context(), spec); !errors.Is(err, errBypass) {
				t.Errorf("Check: err = %v, want errBypass", err)
			}
			if err := r.Run(t.Context(), spec); !errors.Is(err, errBypass) {
				t.Errorf("Run: err = %v, want errBypass", err)
			}
		})
	}
}

// An env file naming the firewall's variable is refused whether or not the
// runtime would let it win over the -e flag (README open question 1): only
// Net sets the firewall. Values are never read into the error.
func TestAppleRuntimeRefusesEnvFilesSettingEgress(t *testing.T) {
	write := func(t *testing.T, content string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "secrets.env")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for name, content := range map[string]string{
		"set":              "GH_TOKEN=x\nISOLATE_EGRESS=tcp:x=1.2.3.4:22\n",
		"set, spaced":      "  ISOLATE_EGRESS = tcp:x=1.2.3.4:22\n",
		"exported":         "export ISOLATE_EGRESS=tcp:x=1.2.3.4:22\n",
		"exported, tab":    "export\tISOLATE_EGRESS=tcp:x=1.2.3.4:22\n",
		"exported, spaces": "export   ISOLATE_EGRESS=tcp:x=1.2.3.4:22\n",
		"quoted key":       "\"ISOLATE_EGRESS\"=tcp:x=1.2.3.4:22\n",
		"named, no value":  "ISOLATE_EGRESS\n",
		"set, CRLF":        "A=1\r\nISOLATE_EGRESS=\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			spec := Spec{Image: ImageRef, Host: Host(), EnvFiles: []string{write(t, content)}}
			r := appleRuntime{bin: filepath.Join(t.TempDir(), "no-container")}
			if err := r.Check(t.Context(), spec); !errors.Is(err, errBypass) {
				t.Errorf("Check: err = %v, want errBypass", err)
			}
			err := r.Run(t.Context(), spec)
			if !errors.Is(err, errBypass) {
				t.Errorf("Run: err = %v, want errBypass", err)
			}
			if err != nil && strings.Contains(err.Error(), "1.2.3.4") {
				t.Errorf("Run: err = %q quotes the file's value", err)
			}
		})
	}
	t.Run("other keys and comments pass", func(t *testing.T) {
		path := write(t, "# ISOLATE_EGRESS=commented out\nGH_TOKEN=x\nISOLATE_EGRESS_NOTE=y\n\n")
		if err := checkEnvFiles([]string{path}); err != nil {
			t.Errorf("checkEnvFiles: %v", err)
		}
	})
	t.Run("an unreadable env file is an error", func(t *testing.T) {
		if err := checkEnvFiles([]string{filepath.Join(t.TempDir(), "missing.env")}); err == nil {
			t.Error("checkEnvFiles succeeded, want an error")
		}
	})
}
