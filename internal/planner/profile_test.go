package planner

import (
	"errors"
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

func TestLoadProfileResolvesPathsAbsoluteFromRelativeProfile(t *testing.T) {
	profile := writeProfile(t, `{"config": "cfg", "secrets-file": ["s.env"]}`)
	t.Chdir(filepath.Dir(profile))
	p, err := loadProfile("./profile.json")
	if err != nil {
		t.Fatal(err)
	}
	abs, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(abs, "cfg"); p.Config != want {
		t.Errorf("config = %q, want %q", p.Config, want)
	}
	if want := filepath.Join(abs, "s.env"); len(p.SecretsFiles) != 1 || p.SecretsFiles[0] != want {
		t.Errorf("secrets-file = %q, want [%q]", p.SecretsFiles, want)
	}
}

func TestLoadProfileRejectsEmptyPath(t *testing.T) {
	if _, err := loadProfile(""); !errors.Is(err, errEmptyPath) {
		t.Fatalf("err = %v, want errEmptyPath", err)
	}
}
