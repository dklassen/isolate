package main

import (
	"fmt"

	"github.com/spf13/pflag"
)

// apply is the old mutation protocol: it sets each of p's non-empty fields
// on fs, skipping flags already set on the command line. The planner now
// does this precedence as typed data merging (applyProfile in planner.go);
// apply survives only because runCmd still runs the old pipeline and is
// deleted, with its flag-name mapping table, when 0004 rewires runCmd.
func (p *profile) apply(fs *pflag.FlagSet) error {
	set := map[string]bool{}
	fs.Visit(func(f *pflag.Flag) { set[f.Name] = true })

	values := []struct {
		flag   string
		values []string
	}{
		{flagAgent, []string{p.Agent}},
		{flagModel, []string{p.Model}},
		{flagNetwork, []string{p.Network}},
		{flagConfig, []string{p.Config}},
		{flagConfigFile, []string{p.ConfigFile}},
		{flagSessions, []string{p.Sessions}},
		{flagFirewallLog, []string{p.FirewallLog}},
		{flagSecretsFile, p.SecretsFiles},
		{flagMemory, []string{p.Memory}},
	}
	for _, v := range values {
		if set[v.flag] {
			continue
		}
		for _, val := range v.values {
			if val == "" {
				continue
			}
			if err := fs.Set(v.flag, val); err != nil {
				return fmt.Errorf("--profile: %s: %w", v.flag, err)
			}
		}
	}
	return nil
}
