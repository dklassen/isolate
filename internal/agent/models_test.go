package agent

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/dklassen/isolate/internal/ollama"
)

// renderedPiModel is one model in pi's models.json, as pi reads it.
type renderedPiModel struct {
	ID            string   `json:"id"`
	Reasoning     bool     `json:"reasoning"`
	Input         []string `json:"input"`
	ContextWindow int      `json:"contextWindow"`
}

// renderedPiProvider is a provider in pi's models.json, as pi reads it.
type renderedPiProvider struct {
	BaseURL string            `json:"baseUrl"`
	API     string            `json:"api"`
	APIKey  string            `json:"apiKey"`
	Models  []renderedPiModel `json:"models"`
}

// pi is told about exactly the models it may run, with what Ollama says
// they can do, at the address the container reaches Ollama by.
func TestPiRendersModelsFromOllama(t *testing.T) {
	pi, err := Lookup("pi")
	if err != nil {
		t.Fatal(err)
	}
	if pi.Models == nil {
		t.Fatal("pi has no Models catalog")
	}
	data, err := pi.Models.Render("http://host.container.internal:11434", []ollama.Model{
		{Name: "muse-glimmer-1.5:latest", Capabilities: []ollama.Capability{"completion", ollama.Vision, ollama.Tools, ollama.Thinking}, ContextLength: 262144},
		{Name: "qwen3-coder:30b", Capabilities: []ollama.Capability{"completion", ollama.Tools}, ContextLength: 262144},
		{Name: "mystery:1"}, // nothing known: pi's defaults stand
	})
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	var got struct {
		Providers map[string]renderedPiProvider `json:"providers"`
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("models.json is not JSON: %v\n%s", err, data)
	}
	want := map[string]renderedPiProvider{"ollama": {
		BaseURL: "http://host.container.internal:11434/v1",
		API:     "openai-completions",
		APIKey:  "ollama", // pi needs one to offer the models; Ollama ignores it
		Models: []renderedPiModel{
			{ID: "muse-glimmer-1.5:latest", Reasoning: true, Input: []string{"text", "image"}, ContextWindow: 262144},
			{ID: "qwen3-coder:30b", Input: []string{"text"}, ContextWindow: 262144},
			{ID: "mystery:1", Input: []string{"text"}}, // no contextWindow: pi's default
		},
	}}
	if !reflect.DeepEqual(got.Providers, want) {
		t.Errorf("providers =\n%+v\nwant\n%+v", got.Providers, want)
	}
}

// pi names an Ollama model by its provider, and reads a --model value back
// with or without it.
func TestPiModelRefAndName(t *testing.T) {
	pi, err := Lookup("pi")
	if err != nil {
		t.Fatal(err)
	}
	if got := pi.Models.Ref("qwen3-coder:30b"); got != "ollama/qwen3-coder:30b" {
		t.Errorf("Ref = %q, want ollama/qwen3-coder:30b", got)
	}
	for ref, want := range map[string]string{
		"ollama/qwen3-coder:30b": "qwen3-coder:30b",
		"qwen3-coder:30b":        "qwen3-coder:30b",
	} {
		if got := pi.Models.Name(ref); got != want {
			t.Errorf("Name(%q) = %q, want %q", ref, got, want)
		}
	}
}
