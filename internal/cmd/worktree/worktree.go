// Package worktree implements CLI subcommands for managing Buddy-isolated git worktrees.
package worktree

import (
	"fmt"
	"text/tabwriter"

	"github.com/hoangndst/buddy-agent/internal/cmdutil"
	core "github.com/hoangndst/buddy-agent/internal/worktree"
	"github.com/spf13/cobra"
)

// NewWorktreeCmd constructs the 'buddy worktree' command group.
func NewWorktreeCmd(f *cmdutil.Factory) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "worktree",
		Short: "Manage Buddy-isolated git worktrees",
		Long:  `List and remove git worktrees managed under .buddy/worktrees/.`,
	}

	cmd.AddCommand(newListCmd(f))
	cmd.AddCommand(newRemoveCmd(f))

	return cmd
}

func newListCmd(f *cmdutil.Factory) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List Buddy-managed git worktrees",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			workDir, err := f.WorkDir()
			if err != nil {
				return fmt.Errorf("failed to determine working directory: %w", err)
			}
			wts, err := core.List(cmd.Context(), workDir)
			if err != nil {
				return err
			}
			if len(wts) == 0 {
				_, err = fmt.Fprintln(f.IOStreams.Out, "No Buddy worktrees found.")
				return err
			}

			tw := tabwriter.NewWriter(f.IOStreams.Out, 0, 4, 2, ' ', 0)
			_, _ = fmt.Fprintln(tw, "NAME\tBRANCH\tPATH")
			for _, wt := range wts {
				_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\n", wt.Name, wt.Branch, wt.Path)
			}
			return tw.Flush()
		},
	}
}

func newRemoveCmd(f *cmdutil.Factory) *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use:   "remove <name>",
		Short: "Remove a Buddy-managed git worktree",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			workDir, err := f.WorkDir()
			if err != nil {
				return fmt.Errorf("failed to determine working directory: %w", err)
			}
			name := args[0]
			if err := core.Remove(cmd.Context(), workDir, name, force); err != nil {
				return err
			}
			_, err = fmt.Fprintf(f.IOStreams.Out, "Removed worktree %q.\n", name)
			return err
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "Force removal even if the worktree contains modified or untracked files")
	return cmd
}
