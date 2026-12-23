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
// they can do, at exactly the endpoint it is given (Ollama's own
// OpenAI-compatible URL, which pi does not build itself).
func TestPiRendersModelsFromOllama(t *testing.T) {
	data, err := piModels{}.Render("http://host.container.internal:11434/v1", []ollama.Model{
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

// pi's --model takes an Ollama model by its name, as is.
func TestPiModelRef(t *testing.T) {
	if got := (piModels{}).Ref("qwen3-coder:30b"); got != "qwen3-coder:30b" {
		t.Errorf("Ref = %q, want qwen3-coder:30b", got)
	}
}
