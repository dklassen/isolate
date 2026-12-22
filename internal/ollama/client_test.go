package ollama_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dklassen/isolate/internal/ollama"
	"github.com/dklassen/isolate/internal/service"
)

// Trimmed from a real Ollama server's responses. glimmer (mlx) has no
// context_length in /api/tags and is loaded, so /api/ps has its running
// context; qwen3-coder is not loaded and /api/tags has its maximum.
const (
	tagsJSON = `{"models":[
		{"name":"muse-glimmer-1.5:latest","model":"muse-glimmer-1.5:latest","digest":"48d59e0e5f2db7772de3d77408f35ee67da3ee92d29a181ff4fed31e64c1e156","details":{"format":"safetensors","runner":"mlx"},"capabilities":["completion","vision","tools","thinking"]},
		{"name":"qwen3-coder:30b","model":"qwen3-coder:30b","digest":"06c1097efce0431c2045fe7b2e5108366e43bee1b4603a7aded8f21689e90bca","details":{"format":"gguf","context_length":262144,"runner":"ggml"},"capabilities":["completion","tools"]},
		{"name":"x/z-image-turbo:latest","model":"x/z-image-turbo:latest","digest":"77b78ce4e88354eaca908f96069046975e1039be6718fbcf0626b36c70abf138","details":{"format":"safetensors","runner":"mlx"},"capabilities":["image"]}
	]}`
	psJSON = `{"models":[
		{"name":"muse-glimmer-1.5:latest","model":"muse-glimmer-1.5:latest","digest":"48d59e0e5f2db7772de3d77408f35ee67da3ee92d29a181ff4fed31e64c1e156","context_length":262144,"runner":"mlx"}
	]}`
	showImageJSON = `{"model_info":{"general.architecture":"zimage","zimage.context_length":4096},"capabilities":["image"]}`
)

func ollamaMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/tags", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(tagsJSON)) })
	mux.HandleFunc("GET /api/ps", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(psJSON)) })
	mux.HandleFunc("POST /api/show", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(showImageJSON)) })
	return mux
}

func fakeServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(ollamaMux())
	t.Cleanup(srv.Close)
	return srv
}

// ollamaHost is an environment whose OLLAMA_HOST is host.
func ollamaHost(host string) func(string) string {
	return func(k string) string {
		if k == "OLLAMA_HOST" {
			return host
		}
		return ""
	}
}

// unset is an environment without OLLAMA_HOST.
func unset(string) string { return "" }

// portOf is the port srv listens on.
func portOf(t *testing.T, srv *httptest.Server) int {
	t.Helper()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}
	return port
}

// configFor is the default config on srv's port.
func configFor(t *testing.T, srv *httptest.Server) ollama.Config {
	t.Helper()
	cfg := ollama.DefaultConfig()
	cfg.Port = portOf(t, srv)
	return cfg
}

// clientFor is the client of srv's config, with OLLAMA_HOST unset.
func clientFor(t *testing.T, srv *httptest.Server) *ollama.Client {
	t.Helper()
	c, err := ollama.NewClient(configFor(t, srv), unset)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	return c
}

func modelNamed(t *testing.T, models []ollama.Model, name string) ollama.Model {
	t.Helper()
	i := slices.IndexFunc(models, func(m ollama.Model) bool { return m.Name == name })
	if i < 0 {
		t.Fatalf("no model %q in %q", name, names(models))
	}
	return models[i]
}

func TestClientListsInstalledModels(t *testing.T) {
	srv := fakeServer(t)
	models, err := clientFor(t, srv).Models(context.Background())
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	if want := []string{"muse-glimmer-1.5:latest", "qwen3-coder:30b", "x/z-image-turbo:latest"}; !slices.Equal(names(models), want) {
		t.Fatalf("models = %q, want %q", names(models), want)
	}

	glimmer := modelNamed(t, models, "muse-glimmer-1.5:latest")
	if glimmer.Digest != glimmerDigest {
		t.Errorf("glimmer digest = %q, want %q", glimmer.Digest, glimmerDigest)
	}
	if !glimmer.Can(ollama.Thinking) || !glimmer.Can(ollama.Vision) || !glimmer.Can(ollama.Tools) {
		t.Errorf("glimmer capabilities = %q, want thinking, vision and tools", glimmer.Capabilities)
	}
	if coder := modelNamed(t, models, "qwen3-coder:30b"); coder.Can(ollama.Thinking) || coder.Can(ollama.Vision) {
		t.Errorf("qwen3-coder capabilities = %q, want neither thinking nor vision", coder.Capabilities)
	}
}

// The context a model runs with is the server's, when it is loaded: that is
// what the server will truncate at. Otherwise the model's own maximum.
func TestClientReportsContextLength(t *testing.T) {
	srv := fakeServer(t)
	models, err := clientFor(t, srv).Models(context.Background())
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	for name, want := range map[string]int{
		"muse-glimmer-1.5:latest": 262144, // loaded: /api/ps
		"qwen3-coder:30b":         262144, // not loaded: /api/tags details
		"x/z-image-turbo:latest":  4096,   // in neither: /api/show model_info
	} {
		if got := modelNamed(t, models, name).ContextLength; got != want {
			t.Errorf("%s ContextLength = %d, want %d", name, got, want)
		}
	}
}

func TestClientReportsUnreachableServer(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	c := clientFor(t, srv)
	srv.Close()
	_, err := c.Models(context.Background())
	if !errors.Is(err, ollama.ErrUnreachable) {
		t.Fatalf("err = %v, want ErrUnreachable", err)
	}
}

func TestClientReportsServerError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	_, err := clientFor(t, srv).Models(context.Background())
	if !errors.Is(err, ollama.ErrUnreachable) {
		t.Fatalf("err = %v, want ErrUnreachable", err)
	}
}

// Compile-time: the client is a host service.
var _ service.Service = (*ollama.Client)(nil)

func TestDefaultConfigIsValid(t *testing.T) {
	if _, err := ollama.NewClient(ollama.DefaultConfig(), unset); err != nil {
		t.Fatalf("NewClient(DefaultConfig()): %v", err)
	}
}

func TestNewClientRejectsAnInvalidConfig(t *testing.T) {
	for name, edit := range map[string]func(*ollama.Config){
		"port 0":       func(c *ollama.Config) { c.Port = 0 },
		"port 65536":   func(c *ollama.Config) { c.Port = 65536 },
		"empty scheme": func(c *ollama.Config) { c.Scheme = "" },
		"zero timeout": func(c *ollama.Config) { c.Timeout = 0 },
	} {
		cfg := ollama.DefaultConfig()
		edit(&cfg)
		if _, err := ollama.NewClient(cfg, unset); err == nil {
			t.Errorf("%s: NewClient succeeded, want an error", name)
		}
	}
}

// The container reaches this machine's port, so the client must dial this
// machine too, and Host carries nothing that has its own field.
func TestNewClientRequiresABareHostNamingThisMachine(t *testing.T) {
	for _, host := range []string{"", "10.0.0.5", "studio.local", "127.0.0.1:11434", "http://127.0.0.1", "[::1]", "127.0.0.1/x", "user@127.0.0.1"} {
		cfg := ollama.DefaultConfig()
		cfg.Host = host
		if _, err := ollama.NewClient(cfg, unset); err == nil {
			t.Errorf("Host %q: NewClient succeeded, want an error", host)
		}
	}
	for _, host := range []string{"127.0.0.1", "127.0.0.2", "::1", "localhost"} {
		cfg := ollama.DefaultConfig()
		cfg.Host = host
		if _, err := ollama.NewClient(cfg, unset); err != nil {
			t.Errorf("Host %q: NewClient: %v", host, err)
		}
	}
}

// The client dials what its config says, on a port no constant could
// supply (fakeServer's is random).
func TestClientDialsItsConfig(t *testing.T) {
	if _, err := clientFor(t, fakeServer(t)).Models(context.Background()); err != nil {
		t.Fatalf("Models: %v", err)
	}
}

func TestClientDialsIPv6Loopback(t *testing.T) {
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "[::1]:0")
	if err != nil {
		t.Skipf("no IPv6 loopback: %v", err)
	}
	srv := &httptest.Server{Listener: ln, Config: &http.Server{Handler: ollamaMux(), ReadHeaderTimeout: time.Second}}
	srv.Start()
	t.Cleanup(srv.Close)
	cfg := configFor(t, srv)
	cfg.Host = "::1"
	c, err := ollama.NewClient(cfg, unset)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if _, err := c.Models(context.Background()); err != nil {
		t.Fatalf("Models: %v", err)
	}
}

// OLLAMA_HOST may name the client's server in any local form, under any of
// this machine's names; the client asks its own config's server.
func TestNewClientAcceptsOllamaHostNamingItsServer(t *testing.T) {
	srv := fakeServer(t)
	p := strconv.Itoa(portOf(t, srv))
	for host, named := range map[string][]string{
		"127.0.0.1": {"", "localhost", "localhost:" + p, "0.0.0.0:" + p, "[::1]:" + p, "http://127.0.0.1:" + p + "/", "HTTP://localhost:" + p, "[::1]", "http://[::1]"},
		"::1":       {"127.0.0.1:" + p, "localhost:" + p},
	} {
		for _, env := range named {
			cfg := configFor(t, srv)
			cfg.Host = host
			c, err := ollama.NewClient(cfg, ollamaHost(env))
			if err != nil {
				t.Fatalf("Host %q, OLLAMA_HOST=%q: NewClient: %v", host, env, err)
			}
			if _, err := c.Models(context.Background()); errors.Is(err, ollama.ErrOtherServer) {
				t.Errorf("Host %q, OLLAMA_HOST=%q: refused as another server: %v", host, env, err)
			}
		}
	}
}

// An OLLAMA_HOST naming another machine, port or scheme is refused before
// anything is asked: a pin checked on one server would not hold for the one
// serving the run. The error names both.
func TestNewClientRefusesOllamaHostNamingAnotherServer(t *testing.T) {
	asked := false
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked = true }))
	t.Cleanup(srv.Close)
	port := portOf(t, srv)
	if port == 11434 {
		t.Skip("test server landed on Ollama's default port")
	}
	p := strconv.Itoa(port)
	for env, named := range map[string]string{
		"other:" + p:                        "http://other:" + p,
		"10.0.0.5:" + p:                     "http://10.0.0.5:" + p,
		"127.0.0.1:" + strconv.Itoa(port+1): "http://127.0.0.1:" + strconv.Itoa(port+1),
		"0.0.0.0:11434":                     "http://127.0.0.1:11434",
		"https://127.0.0.1:" + p:            "https://127.0.0.1:" + p,
	} {
		c, err := ollama.NewClient(configFor(t, srv), ollamaHost(env))
		if err != nil {
			t.Fatalf("OLLAMA_HOST=%q: NewClient: %v", env, err)
		}
		_, err = c.Models(context.Background())
		if !errors.Is(err, ollama.ErrOtherServer) {
			t.Errorf("OLLAMA_HOST=%q: err = %v, want ErrOtherServer", env, err)
			continue
		}
		if dialed := "http://127.0.0.1:" + p; !strings.Contains(err.Error(), named) || !strings.Contains(err.Error(), dialed) {
			t.Errorf("OLLAMA_HOST=%q: err = %q, want it to name %s and %s", env, err, named, dialed)
		}
	}
	if asked {
		t.Error("a refused client asked the server it names")
	}
}

// The service, its port and its agent-facing URL all come from the one
// config.
func TestClientIsTheServiceOfItsConfig(t *testing.T) {
	cfg := ollama.DefaultConfig()
	cfg.Port = 12345
	c, err := ollama.NewClient(cfg, unset)
	if err != nil {
		t.Fatal(err)
	}
	if c.Name() != ollama.ServiceName {
		t.Errorf("Name = %q, want %q", c.Name(), ollama.ServiceName)
	}
	if c.Port() != 12345 {
		t.Errorf("Port = %d, want 12345", c.Port())
	}
	if got, want := c.OpenAIURL("host.container.internal"), "http://host.container.internal:12345/v1"; got != want {
		t.Errorf("OpenAIURL = %q, want %q", got, want)
	}
}
