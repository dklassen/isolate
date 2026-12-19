package ollama_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/dklassen/isolate/internal/ollama"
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

func fakeServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/tags", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(tagsJSON)) })
	mux.HandleFunc("GET /api/ps", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(psJSON)) })
	mux.HandleFunc("POST /api/show", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(showImageJSON)) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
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
	models, err := ollama.NewClient(srv.URL, srv.Client()).Models(context.Background())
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
	models, err := ollama.NewClient(srv.URL, srv.Client()).Models(context.Background())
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
	url := srv.URL
	srv.Close()
	_, err := ollama.NewClient(url, http.DefaultClient).Models(context.Background())
	if !errors.Is(err, ollama.ErrUnreachable) {
		t.Fatalf("err = %v, want ErrUnreachable", err)
	}
}

func TestClientReportsServerError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	_, err := ollama.NewClient(srv.URL, srv.Client()).Models(context.Background())
	if !errors.Is(err, ollama.ErrUnreachable) {
		t.Fatalf("err = %v, want ErrUnreachable", err)
	}
}

// isolate finds the server the way Ollama's own CLI does: OLLAMA_HOST, in
// any of the forms Ollama accepts, else the local default.
func TestBaseURL(t *testing.T) {
	for host, want := range map[string]string{
		"":                       "http://127.0.0.1:11434",
		"0.0.0.0":                "http://127.0.0.1:11434",
		"0.0.0.0:8080":           "http://127.0.0.1:8080",
		"studio.local":           "http://studio.local:11434",
		"studio.local:9000":      "http://studio.local:9000",
		"http://studio.local":    "http://studio.local:11434",
		"https://ollama.example": "https://ollama.example:11434",
		"http://10.0.0.5:11434/": "http://10.0.0.5:11434",
	} {
		got := ollama.BaseURL(func(k string) string {
			if k == "OLLAMA_HOST" {
				return host
			}
			return ""
		})
		if got != want {
			t.Errorf("OLLAMA_HOST=%q: BaseURL = %q, want %q", host, got, want)
		}
	}
}

// The host's client finds its server where OLLAMA_HOST says, with the
// package's own defaults for everything else.
func TestNewHostClientUsesOllamaHost(t *testing.T) {
	srv := fakeServer(t)
	client := ollama.NewHostClient(func(k string) string {
		if k == "OLLAMA_HOST" {
			return srv.URL
		}
		return ""
	})
	models, err := client.Models(context.Background())
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	if len(models) != 3 {
		t.Errorf("models = %q, want the fake server's 3", names(models))
	}
}

// Endpoint is the server's base URL as reached by host, on Ollama's port.
func TestEndpoint(t *testing.T) {
	if got, want := ollama.Endpoint("host.container.internal"), "http://host.container.internal:11434"; got != want {
		t.Errorf("Endpoint = %q, want %q", got, want)
	}
}
