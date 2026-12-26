// Package mcp implements CLI subcommands for managing Model Context Protocol (MCP) servers.
package mcp

import (
	"fmt"
	"path/filepath"

	"github.com/hoangndst/buddy-agent/internal/cmdutil"
	core "github.com/hoangndst/buddy-agent/internal/mcp"
	"github.com/spf13/cobra"
)

// NewCmdMCP constructs the 'buddy mcp' command group.
func NewCmdMCP(f *cmdutil.Factory) *cobra.Command {
	mcpCmd := &cobra.Command{
		Use:   "mcp",
		Short: "Manage Model Context Protocol (MCP) server configurations",
		Long: `Configure, inspect, and remove Model Context Protocol (MCP) servers
operating via local stdio subprocesses or remote Server-Sent Events (SSE).`,
	}

	mcpCmd.AddCommand(NewCmdList(f))
	mcpCmd.AddCommand(NewCmdAdd(f))
	mcpCmd.AddCommand(NewCmdRemove(f))
	mcpCmd.AddCommand(NewCmdLogin(f))
	mcpCmd.AddCommand(newTrustCommand(f, true))
	mcpCmd.AddCommand(newTrustCommand(f, false))

	return mcpCmd
}

func getTargetConfigPath(f *cmdutil.Factory, global bool) (string, error) {
	if global {
		home, err := f.UserHome()
		if err != nil {
			return "", fmt.Errorf("failed to determine user home directory: %w", err)
		}
		return filepath.Join(home, ".buddy", "mcp.json"), nil
	}
	wd, err := f.WorkDir()
	if err != nil {
		return "", fmt.Errorf("failed to determine working directory: %w", err)
	}
	return filepath.Join(wd, ".buddy", "mcp.json"), nil
}

func projectPaths(f *cmdutil.Factory) (string, string, error) {
	dir, err := f.WorkDir()
	if err != nil {
		return "", "", err
	}
	home, err := f.UserHome()
	if err != nil {
		return "", "", err
	}
	if dir == "" || home == "" {
		return "", "", fmt.Errorf("workspace and user home are required")
	}
	return dir, home, nil
}

func newTrustCommand(f *cmdutil.Factory, approve bool) *cobra.Command {
	name, help, action := "untrust", "Revoke project MCP approval for future starts", core.UntrustProject
	message := "Revoked project MCP approval. Restart active sessions to stop existing servers."
	if approve {
		name, help, action = "trust", "Approve the current .buddy/mcp.json after reviewing commands, endpoints and environment expansion", core.TrustProject
		message = "Approved this workspace's current MCP file. Changes require a new review."
	}
	return &cobra.Command{Use: name, Short: help, Args: cobra.NoArgs, RunE: func(_ *cobra.Command, _ []string) error {
		dir, home, err := projectPaths(f)
		if err != nil {
			return err
		}
		if err := action(dir, home); err != nil {
			return err
		}
		_, err = fmt.Fprintln(f.IOStreams.Out, message)
		return err
	}}
}
