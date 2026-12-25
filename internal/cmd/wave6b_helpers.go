package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/hoangndst/buddy-agent/internal/agent/provider"
	"github.com/hoangndst/buddy-agent/internal/cost"
	"github.com/hoangndst/buddy-agent/internal/daemon/protocol"
)

func formatUsageSummary(r *protocol.ConversationContextResult) string {
	if r == nil {
		return "No usage data available."
	}
	model := fallbackString(r.Model, "default")
	estCost := r.EstimatedCostUSD
	cacheRate := r.CacheHitRate
	if estCost == 0 && (r.InputTokens > 0 || r.OutputTokens > 0 || r.CacheReadTokens > 0) {
		bd, _ := cost.EstimateCost(model, cost.TokenUsage{
			InputTokens:      r.InputTokens,
			OutputTokens:     r.OutputTokens,
			CacheReadTokens:  r.CacheReadTokens,
			CacheWriteTokens: r.CacheWriteTokens,
			ReasoningTokens:  r.ReasoningTokens,
		})
		estCost = bd.TotalUSD
		if cacheRate == 0 {
			cacheRate = bd.CacheHitRate
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Session Usage (%s)\n", model)
	if r.ReasoningEffort != "" {
		fmt.Fprintf(&b, "  Effort:     %s\n", r.ReasoningEffort)
	}
	fmt.Fprintf(&b, "  Input:      %d tokens\n", r.InputTokens)
	fmt.Fprintf(&b, "  Output:     %d tokens\n", r.OutputTokens)
	if r.ReasoningTokens > 0 {
		fmt.Fprintf(&b, "  Reasoning:  %d tokens\n", r.ReasoningTokens)
	}
	if r.CacheReadTokens > 0 || r.CacheWriteTokens > 0 {
		fmt.Fprintf(&b, "  Cache read: %d tokens (%.1f%% hit rate)\n", r.CacheReadTokens, cacheRate*100)
		if r.CacheWriteTokens > 0 {
			fmt.Fprintf(&b, "  Cache write: %d tokens\n", r.CacheWriteTokens)
		}
	}
	if estCost > 0 {
		fmt.Fprintf(&b, "  Est. cost:  $%.4f", estCost)
	} else {
		fmt.Fprintf(&b, "  Est. cost:  $0.0000")
	}
	return b.String()
}

func formatTranscriptMarkdown(blocks []TranscriptBlock) string {
	var b strings.Builder
	b.WriteString("# Buddy Conversation Transcript\n\n")
	for _, block := range blocks {
		switch block.Kind {
		case BlockUserMessage:
			b.WriteString("## You\n\n")
			b.WriteString(strings.TrimSpace(block.Body))
			b.WriteString("\n\n")
		case BlockAssistantMessage:
			if block.Role == "reasoning" {
				b.WriteString("## Thinking\n\n")
			} else {
				b.WriteString("## Buddy\n\n")
			}
			b.WriteString(strings.TrimSpace(block.Body))
			b.WriteString("\n\n")
		case BlockToolActivity, BlockSubagentActivity, BlockActivityGroup:
			header := block.Header
			if header == "" && block.Activity != nil {
				header = block.Activity.Tool
				if block.Activity.Summary != "" {
					header += ": " + block.Activity.Summary
				}
			}
			if header == "" {
				header = "Tool"
			}
			fmt.Fprintf(&b, "## Tool — %s\n\n", header)
			if body := strings.TrimSpace(block.Body); body != "" {
				b.WriteString("```\n")
				b.WriteString(body)
				b.WriteString("\n```\n\n")
			}
		case BlockSystemStatus:
			header := block.Header
			if header == "" {
				header = "Status"
			}
			fmt.Fprintf(&b, "## %s\n\n", header)
			b.WriteString(strings.TrimSpace(block.Body))
			b.WriteString("\n\n")
		}
	}
	return b.String()
}

func exportTranscriptMarkdown(workspace, target string, blocks []TranscriptBlock) (string, error) {
	if strings.TrimSpace(workspace) == "" {
		workspace = "."
	}
	trimmed := strings.TrimSpace(target)
	if trimmed == "" {
		return "", errors.New("export filename cannot be empty")
	}
	if filepath.IsAbs(trimmed) {
		return "", fmt.Errorf("export path %q must be relative to workspace", target)
	}
	cleanRel := filepath.Clean(trimmed)
	if cleanRel == "." || cleanRel == ".." || strings.HasPrefix(cleanRel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("export path %q escapes workspace", target)
	}

	content := formatTranscriptMarkdown(blocks)

	root, err := os.OpenRoot(workspace)
	if err != nil {
		return "", fmt.Errorf("open workspace root: %w", err)
	}
	defer func() { _ = root.Close() }()

	if dir := filepath.Dir(cleanRel); dir != "." && dir != "" {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			return "", fmt.Errorf("create export directory %q: %w", dir, err)
		}
	}

	tmpRel := cleanRel + ".tmp"
	f, err := root.OpenFile(tmpRel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", fmt.Errorf("create temp export file: %w", err)
	}
	if _, err := f.WriteString(content); err != nil {
		_ = f.Close()
		_ = root.Remove(tmpRel)
		return "", fmt.Errorf("write export file: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = root.Remove(tmpRel)
		return "", fmt.Errorf("sync export file: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = root.Remove(tmpRel)
		return "", fmt.Errorf("close export file: %w", err)
	}
	if err := root.Rename(tmpRel, cleanRel); err != nil {
		_ = root.Remove(tmpRel)
		return "", fmt.Errorf("finalize export file: %w", err)
	}
	return cleanRel, nil
}

func isImageExtension(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif":
		return true
	default:
		return false
	}
}

func extractImageAttachments(workspace, prompt string) ([]protocol.ImageAttachment, []string) {
	if !strings.Contains(prompt, "@") {
		return nil, nil
	}
	var attachments []protocol.ImageAttachment
	var names []string
	seen := make(map[string]bool)
	for _, field := range strings.Fields(prompt) {
		if !strings.HasPrefix(field, "@") || len(field) < 2 {
			continue
		}
		candidate := strings.TrimPrefix(field, "@")
		candidate = strings.TrimRight(candidate, ",.;:)]}>\"'")
		if !isImageExtension(candidate) || seen[candidate] {
			continue
		}
		seen[candidate] = true
		part, err := provider.LoadImageAttachment(workspace, candidate)
		if err != nil {
			continue
		}
		attachments = append(attachments, protocol.ImageAttachment{
			MIMEType:   part.MIMEType,
			Base64Data: part.Base64Data,
			Filename:   part.Filename,
		})
		names = append(names, candidate)
	}
	return attachments, names
}
