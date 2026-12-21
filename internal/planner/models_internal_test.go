package planner

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A catalog with no store is a broken invariant, not a skip: write must
// refuse it rather than silently dropping the catalog (which would let the
// agent fall back to any model) or failing opaquely in OpenRoot.
func TestRunModelsWriteRefusesCatalogWithoutStore(t *testing.T) {
	m := runModels{file: "agent/models.json", data: []byte("{}")}
	err := m.write("")
	if !errors.Is(err, errNoStoreForCatalog) {
		t.Fatalf("write err = %v, want errNoStoreForCatalog", err)
	}
	if !strings.Contains(err.Error(), "no store") {
		t.Errorf("write err = %v, want it to say there is no store", err)
	}
}

// No catalog means nothing to write, with or without a store.
func TestRunModelsWriteNoCatalogNeedsNoStore(t *testing.T) {
	if err := (runModels{}).write(""); err != nil {
		t.Fatalf("write err = %v, want nil for a catalog-less run", err)
	}
}

// The happy path: the catalog lands in the store, ancestors created.
func TestRunModelsWriteCatalogIntoStore(t *testing.T) {
	dir := t.TempDir()
	m := runModels{file: "agent/models.json", data: []byte("{}")}
	if err := m.write(dir); err != nil {
		t.Fatalf("write: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "agent", "models.json"))
	if err != nil {
		t.Fatalf("catalog not written: %v", err)
	}
	if string(got) != "{}" {
		t.Errorf("catalog = %q, want %q", got, "{}")
	}
}
