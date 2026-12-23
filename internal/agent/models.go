package agent

import (
	"encoding/json"
	"fmt"

	"github.com/dklassen/isolate/internal/ollama"
)

// ollamaProvider is the provider name isolate registers Ollama's models under
// in pi's catalog.
const ollamaProvider = "ollama"

// ModelCatalog is how an agent is told which Ollama models it may run: a
// file isolate writes into its config dir every run, listing only those.
type ModelCatalog interface {
	// File is the container-side path of the catalog, inside ConfigDir.
	File() string
	// Render is the catalog listing models, served at endpoint: the Ollama
	// server's OpenAI-compatible API as the container reaches it
	// (ollama.Client.OpenAIURL), used as given.
	Render(endpoint string, models []ollama.Model) ([]byte, error)
	// Ref is how the agent's --model names the Ollama model
	Ref(name string) string
}

// piModels is pi's models.json: a provider extending pi's catalog with the
// models it lists (pi docs: models.md, models-configuration.md).
type piModels struct {
	file string
}

var _ ModelCatalog = piModels{}

func (p piModels) File() string { return p.file }

// Ref is name as is: pi finds a model by its exact ID.
func (piModels) Ref(name string) string { return name }

type piModelsJSON struct {
	Providers map[string]piProvider `json:"providers"`
}

type piProvider struct {
	BaseURL string    `json:"baseUrl"`
	API     string    `json:"api"`
	APIKey  string    `json:"apiKey"`
	Models  []piModel `json:"models"`
}

type piModel struct {
	ID            string   `json:"id"`
	Reasoning     bool     `json:"reasoning"`
	Input         []string `json:"input"`
	ContextWindow int      `json:"contextWindow,omitempty"`
}

// Render lists models under one "ollama" provider at endpoint, Ollama's
// OpenAI-compatible API. pi needs some API key to offer the models; Ollama
// ignores it. A model's thinking and image input are on only when Ollama
// reports them, and an unknown context is left to pi's default.
func (piModels) Render(endpoint string, models []ollama.Model) ([]byte, error) {
	prov := piProvider{
		BaseURL: endpoint,
		API:     "openai-completions",
		APIKey:  "ollama",
		Models:  make([]piModel, 0, len(models)),
	}
	for _, m := range models {
		input := []string{"text"}
		if m.Can(ollama.Vision) {
			input = append(input, "image")
		}
		prov.Models = append(prov.Models, piModel{
			ID:            m.Name,
			Reasoning:     m.Can(ollama.Thinking),
			Input:         input,
			ContextWindow: m.ContextLength,
		})
	}
	data, err := json.MarshalIndent(piModelsJSON{Providers: map[string]piProvider{ollamaProvider: prov}}, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("%w", err)
	}
	return append(data, '\n'), nil
}
