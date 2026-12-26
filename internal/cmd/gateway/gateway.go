// Package gateway implements CLI subcommands for managing messaging gateway
// sender pairings stored in ~/.buddy/gateway-pairing.json.
package gateway

import (
	"fmt"
	"path/filepath"
	"text/tabwriter"
	"time"

	"github.com/hoangndst/buddy-agent/internal/cmdutil"
	core "github.com/hoangndst/buddy-agent/internal/gateway"
	"github.com/spf13/cobra"
)

// NewGatewayCmd constructs the `buddy gateway` command group.
func NewGatewayCmd(f *cmdutil.Factory) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "gateway",
		Short: "Manage messaging gateway sender pairings",
		Long:  `Approve, list, and revoke messaging gateway senders stored in ~/.buddy/gateway-pairing.json.`,
	}

	cmd.AddCommand(newPairCmd(f))
	cmd.AddCommand(newListCmd(f))
	cmd.AddCommand(newRevokeCmd(f))

	return cmd
}

func openPairingStore(f *cmdutil.Factory) (*core.PairingStore, error) {
	home, err := f.UserHome()
	if err != nil {
		return nil, fmt.Errorf("failed to determine user home directory: %w", err)
	}
	return core.NewPairingStore(filepath.Join(home, ".buddy", "gateway-pairing.json"))
}

func newPairCmd(f *cmdutil.Factory) *cobra.Command {
	return &cobra.Command{
		Use:   "pair <code>",
		Short: "Approve a pending 6-digit gateway pairing code",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			store, err := openPairingStore(f)
			if err != nil {
				return err
			}
			approved, err := store.ApproveCode(args[0])
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(
				f.IOStreams.Out,
				"Approved %s sender %s at %s\n",
				approved.Platform,
				approved.SenderID,
				approved.ApprovedAt.Format(time.RFC3339),
			)
			return err
		},
	}
}

func newListCmd(f *cmdutil.Factory) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List approved gateway senders and pending pairing codes",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			store, err := openPairingStore(f)
			if err != nil {
				return err
			}
			approved := store.ListApproved()
			pending := store.ListPending()
			if len(approved) == 0 && len(pending) == 0 {
				_, err = fmt.Fprintln(f.IOStreams.Out, "No approved senders or pending pairing codes.")
				return err
			}
			tw := tabwriter.NewWriter(f.IOStreams.Out, 0, 2, 2, ' ', 0)
			if len(approved) > 0 {
				_, _ = fmt.Fprintln(tw, "STATUS\tPLATFORM\tSENDER_ID\tDETAIL")
				for _, entry := range approved {
					_, _ = fmt.Fprintf(tw, "approved\t%s\t%s\t%s\n",
						entry.Platform, entry.SenderID, entry.ApprovedAt.Format(time.RFC3339))
				}
			}
			if len(pending) > 0 {
				if len(approved) == 0 {
					_, _ = fmt.Fprintln(tw, "STATUS\tPLATFORM\tSENDER_ID\tDETAIL")
				}
				for _, p := range pending {
					_, _ = fmt.Fprintf(tw, "pending\t%s\t%s\tcode=%s expires=%s\n",
						p.Platform, p.SenderID, p.Code, p.ExpiresAt.Format(time.RFC3339))
				}
			}
			return tw.Flush()
		},
	}
}

func newRevokeCmd(f *cmdutil.Factory) *cobra.Command {
	return &cobra.Command{
		Use:   "revoke <platform> <sender_id>",
		Short: "Revoke an approved gateway sender",
		Args:  cobra.ExactArgs(2),
		RunE: func(_ *cobra.Command, args []string) error {
			store, err := openPairingStore(f)
			if err != nil {
				return err
			}
			if err := store.Revoke(args[0], args[1]); err != nil {
				return err
			}
			_, err = fmt.Fprintf(f.IOStreams.Out, "Revoked %s sender %s\n", args[0], args[1])
			return err
		},
	}
}
