package cmd

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/hoangndst/buddy-agent/internal/agent"
	"github.com/hoangndst/buddy-agent/internal/cmdutil"
	"github.com/hoangndst/buddy-agent/internal/daemon/protocol"
	"github.com/muesli/cancelreader"
)

// Never consume prompt data or piped input as permission to execute a tool.
func terminalDecision(ctx context.Context, streams *cmdutil.IOStreams, tool string, args map[string]any) protocol.PermissionDecision {
	if ctx.Err() != nil || !isInteractive(streams.In) || !isInteractive(streams.Out) {
		return protocol.DecisionDeny
	}
	encoded, err := json.Marshal(args)
	if err != nil {
		return protocol.DecisionDeny
	}
	reader, err := cancelreader.NewReader(streams.In)
	if err != nil {
		return protocol.DecisionDeny
	}
	defer func() { _ = reader.Close() }()
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { reader.Cancel(); close(done) })
	defer func() {
		if !stop() {
			<-done
		}
	}()
	if _, err := fmt.Fprintf(streams.Out, "\nTool %q requests permission with arguments %s\nAllow once? [y/N] ", tool, encoded); err != nil {
		return protocol.DecisionDeny
	}
	line, err := bufio.NewReader(reader).ReadString('\n')
	if err == nil && ctx.Err() == nil {
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "y", "yes":
			return protocol.DecisionAllowOnce
		}
	}
	return protocol.DecisionDeny
}

func localToolApproval(streams *cmdutil.IOStreams) agent.ToolInterceptor {
	return func(ctx context.Context, tool string, raw json.RawMessage) (bool, json.RawMessage, error) {
		args, replacement, err := agent.ApprovalArguments(tool, raw)
		if err != nil {
			return false, nil, err
		}
		if !isInteractive(streams.In) || !isInteractive(streams.Out) {
			return false, nil, &agent.ToolDeniedError{Reason: "interactive approval requires a terminal"}
		}
		decision := terminalDecision(ctx, streams, tool, args)
		return decision == protocol.DecisionAllowOnce, replacement, ctx.Err()
	}
}
