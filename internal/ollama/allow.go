// Package ollama is what isolate knows about the host's Ollama server: the
// models installed on it, and which of them a profile may run.
package ollama

import (
	"errors"
	"fmt"
	"strings"
)

var (
	// ErrNotAllowed is a model the profile's allowlist does not name.
	ErrNotAllowed = errors.New("is not on the profile's model allowlist")
	// ErrNotInstalled is an allowed model the server does not have.
	ErrNotInstalled = errors.New("is allowed but not installed on the Ollama server")
	// ErrDigestMismatch is a pinned model the server has under another
	// digest: other weights than the ones the profile trusts.
	ErrDigestMismatch = errors.New("is installed with a different digest than the profile pins")
)

// Rule allows one model by name, and, if pinned, only under one digest.
// Build one with Pinned or Named.
type Rule struct {
	name   string
	digest string // "" allows any digest
}

// Pinned allows name only under digest: the exact weights, whichever server
// is serving them.
func Pinned(name, digest string) Rule {
	return Rule{name: name, digest: normalizeDigest(digest)}
}

// Named allows whatever the server has under name.
func Named(name string) Rule { return Rule{name: name} }

// Name is the Ollama model name the rule allows.
func (r Rule) Name() string { return r.name }

// Digest is the pinned digest, or "" for a Named rule.
func (r Rule) Digest() string { return r.digest }

// admits reports whether m is the model r allows.
func (r Rule) admits(m Model) bool {
	return m.Name == r.name && (r.digest == "" || normalizeDigest(m.Digest) == r.digest)
}

// Resolved is what a profile's rules make of one server's models.
type Resolved struct {
	// Run is the model the run starts with.
	Run Model
	// Allowed is every installed model the rules admit, Run included, in
	// rule order.
	Allowed []Model
}

// Resolve admits the installed models rules allow and checks that run, the
// model the run starts with, is one of them. The error says why not: not
// allowed, not installed, or installed under another digest than pinned.
func Resolve(installed []Model, rules []Rule, run string) (Resolved, error) {
	var res Resolved
	for _, r := range rules {
		for _, m := range installed {
			if r.admits(m) {
				res.Allowed = append(res.Allowed, m)
			}
		}
	}
	for _, m := range res.Allowed {
		if m.Name == run {
			res.Run = m
			return res, nil
		}
	}
	return Resolved{}, explain(installed, rules, run)
}

// explain says why run is not admitted.
func explain(installed []Model, rules []Rule, run string) error {
	if len(rules) == 0 {
		return fmt.Errorf("model %q %w: the profile allows no models", run, ErrNotAllowed)
	}
	var rule *Rule
	for i := range rules {
		if rules[i].name == run {
			rule = &rules[i]
			break
		}
	}
	if rule == nil {
		return fmt.Errorf("model %q %w", run, ErrNotAllowed)
	}
	for _, m := range installed {
		if m.Name == run {
			return fmt.Errorf("model %q %w (pinned %s, server has %s)", run, ErrDigestMismatch, rule.digest, normalizeDigest(m.Digest))
		}
	}
	return fmt.Errorf("model %q %w", run, ErrNotInstalled)
}

// normalizeDigest drops the "sha256:" prefix Ollama shows in some places and
// not others.
func normalizeDigest(d string) string {
	return strings.TrimPrefix(strings.ToLower(d), "sha256:")
}
