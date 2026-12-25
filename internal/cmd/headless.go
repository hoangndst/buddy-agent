package cmd

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/hoangndst/buddy-agent/internal/agent"
	"github.com/hoangndst/buddy-agent/internal/agent/provider"
	"github.com/hoangndst/buddy-agent/internal/cmdutil"
	"github.com/hoangndst/buddy-agent/internal/persistence"
)

const (
	outputFormatText       = "text"
	outputFormatJSON       = "json"
	outputFormatStreamJSON = "stream-json"
)

func validateOutputFormat(format string) error {
	switch format {
	case outputFormatText, outputFormatJSON, outputFormatStreamJSON:
		return nil
	default:
		return fmt.Errorf("invalid --output-format %q: must be one of text, json, stream-json", format)
	}
}

type headlessUsage struct {
	PromptTokens     int64 `json:"prompt_tokens"`
	CompletionTokens int64 `json:"completion_tokens"`
	ReasoningTokens  int64 `json:"reasoning_tokens"`
	TotalTokens      int64 `json:"total_tokens"`
}

type headlessEmitter struct {
	mu     sync.Mutex
	w      io.Writer
	stream bool
}

func (e *headlessEmitter) emit(payload map[string]any) {
	if !e.stream {
		return
	}
	e.writeJSON(payload)
}

func (e *headlessEmitter) writeJSON(payload map[string]any) {
	e.mu.Lock()
	defer e.mu.Unlock()
	b, err := json.Marshal(payload)
	if err != nil {
		return
	}
	_, _ = e.w.Write(append(b, '\n'))
}

func (e *headlessEmitter) handleEvent(ev agent.Event) {
	switch ev.Type {
	case agent.EventTextDelta:
		if ev.Content != "" {
			e.emit(map[string]any{
				"type": "text_delta",
				"text": ev.Content,
			})
		}
	case agent.EventReasoningDelta:
		if ev.Content != "" {
			e.emit(map[string]any{
				"type": "reasoning_delta",
				"text": ev.Content,
			})
		}
	case agent.EventToolCall:
		e.emit(map[string]any{
			"type":         "tool_start",
			"step":         ev.Step,
			"tool_call_id": ev.ToolCallID,
			"tool_name":    ev.ToolName,
			"tool_args":    ev.ToolArgs,
		})
	case agent.EventToolResult:
		e.emit(map[string]any{
			"type":         "tool_result",
			"step":         ev.Step,
			"tool_call_id": ev.ToolCallID,
			"tool_name":    ev.ToolName,
			"tool_result":  ev.ToolResult,
			"exit_code":    ev.ToolExitCode,
			"duration_ms":  ev.Duration.Milliseconds(),
		})
	}
}

func generateHeadlessSessionID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return fmt.Sprintf("sess_%s", hex.EncodeToString(b))
}

func runHeadlessTask(ctx context.Context, f *cmdutil.Factory, task, format string, images []provider.ImagePart, resumeSessionID string) error {
	task = strings.TrimSpace(task)
	resumeSessionID = strings.TrimSpace(resumeSessionID)
	if task == "" && resumeSessionID == "" {
		return fmt.Errorf("a task prompt is required for --output-format %s", format)
	}
	cfg, err := f.ConfigLoader()
	if err != nil {
		return fmt.Errorf("failed to load configuration: %w", err)
	}
	workspace := "."
	model := ""
	if cfg != nil {
		if cfg.WorkspaceDir != "" {
			workspace = cfg.WorkspaceDir
		}
		model = cfg.Model
	}

	emitter := &headlessEmitter{
		w:      f.IOStreams.Out,
		stream: format == outputFormatStreamJSON,
	}

	sessionID := resumeSessionID
	if sessionID == "" {
		sessionID = generateHeadlessSessionID()
	}

	engine, cleanup, err := setupEngineWithEventHandlerAndSessionID(ctx, f, emitter.handleEvent, sessionID)
	if err != nil {
		return err
	}
	defer cleanup()

	if len(images) > 0 {
		engine.AttachImages(images)
	}

	emitter.emit(map[string]any{
		"type":       "init",
		"session_id": sessionID,
		"model":      model,
		"workspace":  workspace,
	})

	var finalText string
	var runErr error
	if resumeSessionID != "" {
		finalText, runErr = engine.Resume(ctx, resumeSessionID, 0)
	} else {
		finalText, runErr = engine.Run(ctx, task)
	}

	var usage persistence.TokenUsage
	if execRes := engine.LastExecutionResult(); execRes != nil {
		if execRes.SessionID != "" {
			sessionID = execRes.SessionID
		}
		usage = execRes.TokenUsage
	}

	resultPayload := map[string]any{
		"type":       "result",
		"session_id": sessionID,
		"text":       finalText,
		"usage": headlessUsage{
			PromptTokens:     usage.PromptTokens,
			CompletionTokens: usage.CompletionTokens,
			ReasoningTokens:  usage.ReasoningTokens,
			TotalTokens:      usage.TotalTokens,
		},
		"is_error": runErr != nil,
	}
	if runErr != nil {
		resultPayload["error"] = runErr.Error()
	}
	emitter.writeJSON(resultPayload)
	return runErr
}
