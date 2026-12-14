package cli

import "github.com/spf13/cobra"

// This file has the helper of the commands of later phases. Each such
// feature keeps its commands in a file of its own (later_<feature>.go),
// and the test of its gate in gate_<feature>_test.go. The change that
// ships a feature deletes these two files, and does not change this file.

func laterCmd(use, short, feature string, n int) *cobra.Command {
	return &cobra.Command{
		Use:                use,
		Short:              short,
		DisableFlagParsing: true,
		RunE:               func(*cobra.Command, []string) error { return phase(feature, n) },
	}
}
