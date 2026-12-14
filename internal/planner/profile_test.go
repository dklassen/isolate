package planner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeProfile(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "profile.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadProfileRejectsUnknownKeys(t *testing.T) {
	const typo = "netwrok" //nolint:misspell // the misspelled key is the test input
	_, err := loadProfile(writeProfile(t, `{"`+typo+`": "ollama"}`))
	if err == nil || !strings.Contains(err.Error(), typo) {
		t.Fatalf("err = %v, want it to name the unknown key", err)
	}
}
