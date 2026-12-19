package agent

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/dklassen/isolate/internal/ollama"
)

// ollamaProvider is the provider name isolate registers Ollama's models
// under, and so the prefix of a model given to an agent as --model.
const ollamaProvider = "ollama"

// ModelCatalog is how an agent is told which Ollama models it may run: a
// file isolate writes into its config dir every run, listing only those.
type ModelCatalog interface {
	// File is the container-side path of the catalog, inside ConfigDir.
	File() string
	// Render is the catalog listing models, served at endpoint, the
	// container-side base URL of the Ollama server.
	Render(endpoint string, models []ollama.Model) ([]byte, error)
	// Ref is how the agent's --model names the Ollama model called name.
	Ref(name string) string
	// Name is the Ollama model a --model value refers to.
	Name(ref string) string
}

// piModels is pi's models.json: a provider extending pi's catalog with the
// models it lists (pi docs: models.md, models-configuration.md).
type piModels struct {
	file string
}

func (p piModels) File() string { return p.file }

func (piModels) Ref(name string) string { return ollamaProvider + "/" + name }

func (piModels) Name(ref string) string { return strings.TrimPrefix(ref, ollamaProvider+"/") }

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

// Render lists models under one "ollama" provider on Ollama's
// OpenAI-compatible API. pi needs some API key to offer the models; Ollama
// ignores it. A model's thinking and image input are on only when Ollama
// reports them, and an unknown context is left to pi's default.
func (piModels) Render(endpoint string, models []ollama.Model) ([]byte, error) {
	prov := piProvider{
		BaseURL: strings.TrimSuffix(endpoint, "/") + "/v1",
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
