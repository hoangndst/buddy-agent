package serve

import (
	"context"
	"fmt"

	"github.com/hoangndst/buddy-agent/internal/client"
	"github.com/hoangndst/buddy-agent/internal/daemon/protocol"
	"github.com/hoangndst/buddy-agent/internal/policy"
)

type daemonBackend struct {
	client  *client.Client
	workDir string
	policy  policy.Policy
}

func (b *daemonBackend) ListConversations(_ context.Context, workDir string, limit int) ([]ConversationItem, error) {
	if workDir == "" {
		workDir = b.workDir
	}
	res, err := b.client.ListConversations(protocol.ConversationListParams{
		WorkspaceDir: workDir,
		Limit:        limit,
	})
	if err != nil {
		return nil, err
	}
	items := make([]ConversationItem, 0, len(res.Conversations))
	for _, c := range res.Conversations {
		items = append(items, ConversationItem{
			ID:        c.ConversationID,
			Title:     c.Title,
			Task:      c.Task,
			State:     c.State,
			CreatedAt: c.CreatedAt,
			UpdatedAt: c.UpdatedAt,
		})
	}
	return items, nil
}

func (b *daemonBackend) StartConversation(_ context.Context, req CreateConversationRequest) (ConversationItem, error) {
	ws := req.WorkDir
	if ws == "" {
		ws = b.workDir
	}
	tok, err := GenerateToken()
	if err != nil {
		return ConversationItem{}, err
	}
	res, err := b.client.StartConversation(protocol.ConversationStartParams{
		Policy:       b.policy,
		StartID:      "srv-start-" + tok[:16],
		SubmissionID: "srv-sub-" + tok[16:32],
		Prompt:       req.Prompt,
		Mode:         "queue",
		WorkspaceDir: ws,
		Model:        req.Model,
		Env:          []string{},
	})
	if err != nil {
		return ConversationItem{}, err
	}
	return ConversationItem{
		ID:    res.ConversationID,
		Task:  req.Prompt,
		State: "running",
	}, nil
}

func (b *daemonBackend) SubmitMessageStream(ctx context.Context, conversationID string, req SubmitMessageRequest, emit func(SSEEvent) error) error {
	subID := req.SubmissionID
	if subID == "" {
		tok, err := GenerateToken()
		if err != nil {
			return err
		}
		subID = "srv-" + tok[:16]
	}
	mode := req.Mode
	if mode == "" {
		mode = "queue"
	}

	subRes, err := b.client.SubmitConversation(protocol.ConversationSubmitParams{
		ConversationID: conversationID,
		SubmissionID:   subID,
		Prompt:         req.Prompt,
		Mode:           mode,
	})
	if err != nil {
		return fmt.Errorf("submit conversation %s: %w", conversationID, err)
	}

	if err := emit(SSEEvent{
		Event: "accepted",
		Data:  subRes,
	}); err != nil {
		return err
	}

	events := b.client.ConversationEvents()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case ev, ok := <-events:
			if !ok {
				return nil
			}
			if ev.ConversationID != "" && ev.ConversationID != conversationID {
				continue
			}
			if err := emit(SSEEvent{
				ID:    ev.EventID,
				Event: ev.Type,
				Data:  ev,
			}); err != nil {
				return err
			}
			if ev.Type == "finished" {
				return nil
			}
		}
	}
}

func (b *daemonBackend) CronStatus(_ context.Context) (*protocol.CronStatusResult, error) {
	return b.client.CronStatus()
}
