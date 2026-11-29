package cli

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"
)

func agentGuideCmd() *cobra.Command {
	var strict bool
	var outFile string
	cmd := &cobra.Command{Use: "agent-guide", Short: "Print agent guidance for using trace-graph", RunE: func(cmd *cobra.Command, _ []string) error {
		text := `trace-graph agent guide

Use trace-graph to inspect repository symbols and relationships before editing.
Run trace-graph refresh after indexing changes. Prefer def, neighbors, impact,
context, and inspect commands over manual file scanning.
`
		if strict {
			text += `
STRICT MODE: mandatory tool-use rules
- Always run trace-graph context or inspect before modifying a symbol.
- Always check trace-graph impact before changing a function signature.
- Never edit code without consulting trace-graph dead-code and boundaries.
- Treat unresolved symbols as unknown: do not guess targets.
- Re-run trace-graph refresh after every edit and verify affected hunks.
`
		}
		if outFile != "" {
			if err := writeFile(outFile, text); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Wrote agent guide to %s\n", outFile)
			return nil
		}
		fmt.Fprint(cmd.OutOrStdout(), text)
		return nil
	}}
	cmd.Flags().BoolVar(&strict, "strict", false, "include mandatory tool-use rules (use --write to save)")
	cmd.Flags().StringVar(&outFile, "write", "", "write the agent guide to a file")
	return cmd
}

func writeFile(path, content string) error {
	return os.WriteFile(path, []byte(content), 0644)
}
