package ollama

import (
	"context"
	"slices"
)

// Capability is something Ollama reports a model can do.
type Capability string

// The capabilities isolate passes on to agents.
const (
	Tools    Capability = "tools"
	Vision   Capability = "vision"
	Thinking Capability = "thinking"
)

// Model is one model installed on an Ollama server.
type Model struct {
	// Name is the model's Ollama name, e.g. "qwen3-coder:30b".
	Name string
	// Digest identifies the model's exact weights.
	Digest string
	// Capabilities are what Ollama reports the model can do.
	Capabilities []Capability
	// ContextLength is the context, in tokens, the server runs the model
	// with when it is loaded, else the model's own maximum; 0 is unknown.
	ContextLength int
}

// Can reports whether Ollama says m has capability c.
func (m Model) Can(c Capability) bool { return slices.Contains(m.Capabilities, c) }

// Catalog lists the models installed on an Ollama server.
type Catalog interface {
	Models(ctx context.Context) ([]Model, error)
}
