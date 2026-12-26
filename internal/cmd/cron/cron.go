// Package cron implements CLI subcommands for managing scheduled Buddy jobs.
package cron

import (
	"fmt"
	"text/tabwriter"
	"time"

	"github.com/hoangndst/buddy-agent/internal/client"
	"github.com/hoangndst/buddy-agent/internal/cmdutil"
	core "github.com/hoangndst/buddy-agent/internal/cron"
	"github.com/hoangndst/buddy-agent/internal/daemon"
	"github.com/hoangndst/buddy-agent/internal/daemon/protocol"
	"github.com/spf13/cobra"
)

// NewCronCmd constructs the 'buddy cron' command group.
func NewCronCmd(f *cmdutil.Factory) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "cron",
		Short: "Manage scheduled cron jobs for Buddy",
		Long:  `Add, list, pause, resume, and remove scheduled jobs stored in ~/.buddy/cron.json.`,
	}

	cmd.AddCommand(newAddCmd(f))
	cmd.AddCommand(newListCmd(f))
	cmd.AddCommand(newPauseCmd(f))
	cmd.AddCommand(newResumeCmd(f))
	cmd.AddCommand(newRemoveCmd(f))

	return cmd
}

func openScheduler(f *cmdutil.Factory) (*core.Scheduler, error) {
	home, err := f.UserHome()
	if err != nil {
		return nil, fmt.Errorf("failed to determine user home directory: %w", err)
	}
	return core.NewScheduler(core.DefaultStorePath(home))
}

func newAddCmd(f *cmdutil.Factory) *cobra.Command {
	var name, schedule, prompt, workDir string
	cmd := &cobra.Command{
		Use:   "add",
		Short: "Add a scheduled cron job",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			sched, err := openScheduler(f)
			if err != nil {
				return err
			}
			if workDir == "" && f.WorkDir != nil {
				if wd, err := f.WorkDir(); err == nil {
					workDir = wd
				}
			}
			job, err := sched.Add(name, schedule, prompt, workDir, time.Now())
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(f.IOStreams.Out, "Added job %s (next run: %s)\n", job.ID, job.NextRunAt.Format(time.RFC3339))
			return err
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "Optional human-readable name for the job")
	cmd.Flags().StringVar(&schedule, "schedule", "", "5-field cron schedule expression (required)")
	cmd.Flags().StringVar(&prompt, "prompt", "", "Prompt to execute when due (required)")
	cmd.Flags().StringVar(&workDir, "workdir", "", "Working directory for the job (defaults to current directory)")
	_ = cmd.MarkFlagRequired("schedule")
	_ = cmd.MarkFlagRequired("prompt")
	return cmd
}

func fetchDaemonCronStatuses(socketPath string) map[string]protocol.CronJobStatusEntry {
	if socketPath == "" {
		socketPath = daemon.GetDefaultSocketPath()
	}
	cl, err := client.Connect(socketPath)
	if err != nil {
		return nil
	}
	defer func() { _ = cl.Close() }()
	res, err := cl.CronStatus()
	if err != nil || res == nil {
		return nil
	}
	out := make(map[string]protocol.CronJobStatusEntry, len(res.Jobs))
	for _, entry := range res.Jobs {
		out[entry.JobID] = entry
	}
	return out
}

func newListCmd(f *cmdutil.Factory) *cobra.Command {
	var socketPath string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List scheduled cron jobs",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			sched, err := openScheduler(f)
			if err != nil {
				return err
			}
			jobs := sched.List()
			if len(jobs) == 0 {
				_, err = fmt.Fprintln(f.IOStreams.Out, "No cron jobs configured.")
				return err
			}

			statuses := fetchDaemonCronStatuses(socketPath)

			tw := tabwriter.NewWriter(f.IOStreams.Out, 0, 4, 2, ' ', 0)
			_, _ = fmt.Fprintln(tw, "ID\tNAME\tSCHEDULE\tSTATUS\tNEXT RUN\tLAST RUN\tERROR\tPROMPT")
			for _, j := range jobs {
				status := "active"
				if j.Paused {
					status = "paused"
				}
				next := "-"
				if !j.NextRunAt.IsZero() && !j.Paused {
					next = j.NextRunAt.Format(time.RFC3339)
				}
				lastRun := "-"
				lastErr := "-"
				if st, ok := statuses[j.ID]; ok {
					switch {
					case st.FinishedAt != "":
						lastRun = st.FinishedAt
					case st.StartedAt != "":
						lastRun = st.StartedAt
					}
					if st.Error != "" {
						lastErr = st.Error
					}
				}
				_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", j.ID, j.Name, j.Schedule, status, next, lastRun, lastErr, j.Prompt)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&socketPath, "socket", "", "Path to the daemon Unix domain socket")
	return cmd
}

func newPauseCmd(f *cmdutil.Factory) *cobra.Command {
	return &cobra.Command{
		Use:   "pause <id>",
		Short: "Pause a scheduled cron job",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			sched, err := openScheduler(f)
			if err != nil {
				return err
			}
			if err := sched.Pause(args[0]); err != nil {
				return err
			}
			_, err = fmt.Fprintf(f.IOStreams.Out, "Paused job %s.\n", args[0])
			return err
		},
	}
}

func newResumeCmd(f *cmdutil.Factory) *cobra.Command {
	return &cobra.Command{
		Use:   "resume <id>",
		Short: "Resume a paused cron job",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			sched, err := openScheduler(f)
			if err != nil {
				return err
			}
			if err := sched.Resume(args[0], time.Now()); err != nil {
				return err
			}
			_, err = fmt.Fprintf(f.IOStreams.Out, "Resumed job %s.\n", args[0])
			return err
		},
	}
}

func newRemoveCmd(f *cmdutil.Factory) *cobra.Command {
	return &cobra.Command{
		Use:   "remove <id>",
		Short: "Remove a scheduled cron job",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			sched, err := openScheduler(f)
			if err != nil {
				return err
			}
			if err := sched.Remove(args[0]); err != nil {
				return err
			}
			_, err = fmt.Fprintf(f.IOStreams.Out, "Removed job %s.\n", args[0])
			return err
		},
	}
}
