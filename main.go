// Command isolate runs an AI coding agent in a container whose only writable
// host path is the one folder it is given.
package main

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/dklassen/isolate/internal/version"
)

func main() {
	root := &cobra.Command{
		Use:           "isolate",
		Short:         "Run an AI coding agent in a container whose only writable host path is the one folder it is given",
		SilenceErrors: true,
		SilenceUsage:  true,
	}
	root.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		return fmt.Errorf("%w (see '%s --help'; use '--' to pass arguments through to the agent)", err, cmd.CommandPath())
	})
	root.AddCommand(newRunCmd(), newGenerateCmd(), &cobra.Command{
		Use:   "version",
		Short: "Print the isolate version",
		Args:  cobra.NoArgs,
		Run:   func(*cobra.Command, []string) { fmt.Println("isolate " + version.Version) },
	})
	if cmd, err := root.ExecuteC(); err != nil {
		if cmd != root {
			err = fmt.Errorf("%s: %w", cmd.Name(), err)
		}
		fatalf("%v", err)
	}
}
