package planner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/dklassen/isolate/internal/agent"
	"github.com/dklassen/isolate/internal/ollama"
)

// runModels is what model resolution makes of this run: the --model to pass,
// the models it may use and the catalog file telling the agent so. A profile
// that skips resolution has only model, as given.
type runModels struct {
	// model is the agent's --model, or "" to pass none.
	model string
	// names are the allowed models the server has, in allowlist order.
	names []string
	// file is the catalog's path inside the agent's config dir.
	file string
	// data is the catalog to write there.
	data []byte
}

// resolveModels settles the run's model, model being --model as given ("" for
// none): the profile's marked default unless --model names another. It
// checks that model against the profile's allowlist and
// the Ollama server, and renders the agent's catalog of the allowed models
// the server has, at its OpenAI-compatible API as reached from host (the
// container's alias for it). It only reads: nothing is written until every check of
// the run has passed. A profile that resolves models needs an agent with a
// Models catalog.
func (p Planner) resolveModels(ctx context.Context, ag *agent.Harness, prof profile, model, host string) (runModels, error) {
	name, ok := prof.ModelService()
	if !ok {
		return runModels{model: model}, nil
	}
	server, err := modelServer(p.services, name)
	if err != nil {
		return runModels{}, fmt.Errorf("--profile %q: %w", prof.name, err)
	}
	rules := prof.Models()
	installed, err := server.Models(ctx)
	if err != nil {
		return runModels{}, fmt.Errorf("--profile %q: %w", prof.name, err)
	}
	run := prof.DefaultModel()
	if model != "" {
		run = model
	}
	res, err := ollama.Resolve(installed, rules, run)
	if err != nil {
		return runModels{}, fmt.Errorf("--model: %w (profile %q)", err, prof.name)
	}
	data, err := ag.Models.Render(server.OpenAIURL(host), res.Allowed)
	if err != nil {
		return runModels{}, fmt.Errorf("models: %w", err)
	}
	file, err := filepath.Rel(ag.ConfigDir, ag.Models.File())
	if err != nil {
		return runModels{}, fmt.Errorf("models: %w", err)
	}
	names := make([]string, len(res.Allowed))
	for i, m := range res.Allowed {
		names[i] = m.Name
	}
	return runModels{model: ag.Models.Ref(res.Run.Name), names: names, file: file, data: data}, nil
}

// errNoStoreForCatalog: a catalog (file != "") with no store to write it
// into. Plan refuses such a run up front via storeFiles, but write enforces
// the invariant itself so no caller can skip the catalog by passing "".
var errNoStoreForCatalog = errors.New("model catalog has no store to write into")

// write puts the catalog into the store at stateDir, replacing whatever is
// there; with no catalog there is nothing to write. A catalog always has a
// store: Plan refuses a profile that resolves models but has none, and
// write refuses one passed "" rather than skipping it. Like every store
// write it goes through an os.Root: the agent may have left a link where
// the file belongs.
func (m runModels) write(stateDir string) error {
	if m.file == "" {
		return nil
	}
	if stateDir == "" {
		return fmt.Errorf("models: %w", errNoStoreForCatalog)
	}
	root, err := os.OpenRoot(stateDir)
	if err != nil {
		return fmt.Errorf("models: %w", err)
	}
	defer root.Close()
	if err := ensureAncestors(root, m.file); err != nil {
		return fmt.Errorf("models: %w", err)
	}
	if err := replaceFile(root, m.file, m.data); err != nil {
		return fmt.Errorf("models: %w", err)
	}
	return nil
}
