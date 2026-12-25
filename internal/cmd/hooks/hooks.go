// Package hooks implements CLI subcommands for inspecting and approving lifecycle hooks.
package hooks

import (
	"fmt"
	"strings"

	"github.com/hoangndst/buddy-agent/internal/cmdutil"
	core "github.com/hoangndst/buddy-agent/internal/hooks"
	"github.com/spf13/cobra"
)

// NewHooksCmd constructs the 'buddy hooks' command group.
func NewHooksCmd(f *cmdutil.Factory) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "hooks",
		Short: "Inspect and manage deterministic lifecycle hooks",
		Long: `List configured lifecycle hooks from ~/.buddy/hooks.json and .buddy/hooks.json,
and approve or revoke trust for project-local hook configurations.`,
	}

	cmd.AddCommand(newListCmd(f))
	cmd.AddCommand(newTrustCmd(f, true))
	cmd.AddCommand(newTrustCmd(f, false))

	return cmd
}

func resolvePaths(f *cmdutil.Factory) (workDir, userHome string, err error) {
	workDir, err = f.WorkDir()
	if err != nil {
		return "", "", fmt.Errorf("failed to determine working directory: %w", err)
	}
	userHome, err = f.UserHome()
	if err != nil {
		return "", "", fmt.Errorf("failed to determine user home directory: %w", err)
	}
	if strings.TrimSpace(workDir) == "" || strings.TrimSpace(userHome) == "" {
		return "", "", fmt.Errorf("workspace and user home are required")
	}
	return workDir, userHome, nil
}

func newListCmd(f *cmdutil.Factory) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List configured lifecycle hooks",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			workDir, userHome, err := resolvePaths(f)
			if err != nil {
				return err
			}
			cfg, err := core.LoadConfig(workDir, userHome)
			if err != nil {
				return err
			}

			out := f.IOStreams.Out
			if cfg.ProjectUntrusted {
				_, _ = fmt.Fprintln(out, "Warning: .buddy/hooks.json is untrusted and skipped. Run 'buddy hooks trust' after reviewing it.")
			}

			count := 0
			for _, event := range core.AllEvents {
				rules := cfg.Hooks[event]
				if len(rules) == 0 {
					continue
				}
				_, _ = fmt.Fprintf(out, "%s:\n", event)
				for _, rule := range rules {
					matcher := rule.Matcher
					if matcher == "" {
						matcher = "*"
					}
					for _, h := range rule.Hooks {
						count++
						if h.Timeout > 0 {
							_, _ = fmt.Fprintf(out, "  [%s] %s (timeout: %ds)\n", matcher, h.Command, h.Timeout)
						} else {
							_, _ = fmt.Fprintf(out, "  [%s] %s\n", matcher, h.Command)
						}
					}
				}
			}

			if count == 0 && !cfg.ProjectUntrusted {
				_, _ = fmt.Fprintln(out, "No hooks configured.")
			}
			return nil
		},
	}
}

func newTrustCmd(f *cmdutil.Factory, approve bool) *cobra.Command {
	name := "untrust"
	short := "Revoke approval for .buddy/hooks.json"
	action := core.UntrustProject
	msg := "Revoked project hooks approval."
	if approve {
		name = "trust"
		short = "Approve the current .buddy/hooks.json after reviewing its commands"
		action = core.TrustProject
		msg = "Approved this workspace's current .buddy/hooks.json. Changes require re-approval."
	}

	return &cobra.Command{
		Use:   name,
		Short: short,
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			workDir, userHome, err := resolvePaths(f)
			if err != nil {
				return err
			}
			if err := action(workDir, userHome); err != nil {
				return err
			}
			_, err = fmt.Fprintln(f.IOStreams.Out, msg)
			return err
		},
	}
}
