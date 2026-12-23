package planner

import (
	"os"
	"path/filepath"
	"testing"
)

// No catalog means nothing to write.
func TestRunModelsWriteNoCatalogWritesNothing(t *testing.T) {
	dir := t.TempDir()
	if err := (runModels{}).write(dir); err != nil {
		t.Fatalf("write err = %v, want nil for a catalog-less run", err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("store holds %v (err %v), want nothing written", entries, err)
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
