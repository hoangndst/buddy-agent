package lsp

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

const maxPostEditDiagnosticLines = 20

// PostEditDiagnosticsFormatter returns a callback suitable for agent.WithPostEditDiagnostics
// that queries mgr for each modified path and formats Error/Warning diagnostics concisely.
func PostEditDiagnosticsFormatter(mgr *Manager, workspace string) func(ctx context.Context, paths []string) string {
	if mgr == nil || workspace == "" {
		return nil
	}
	return func(ctx context.Context, paths []string) string {
		if len(paths) == 0 {
			return ""
		}
		var lines []string
		for _, p := range paths {
			if ctx.Err() != nil {
				break
			}
			fullPath := p
			if !filepath.IsAbs(fullPath) {
				fullPath = filepath.Join(workspace, fullPath)
			}
			fileDiags, err := mgr.Diagnostics(ctx, workspace, fullPath)
			if err != nil {
				if errors.Is(err, ErrServerUnavailable) || errors.Is(err, ErrUnsupportedLanguage) || errors.Is(err, ErrManagerClosed) {
					continue
				}
				continue
			}
			for _, fd := range fileDiags {
				displayPath := p
				if fd.Path != "" {
					if rel, relErr := filepath.Rel(workspace, fd.Path); relErr == nil && !strings.HasPrefix(rel, "..") {
						displayPath = rel
					} else {
						displayPath = fd.Path
					}
				}
				for _, d := range fd.Diagnostics {
					if d.Severity != SeverityError && d.Severity != SeverityWarning {
						continue
					}
					msg := strings.TrimSpace(strings.ReplaceAll(d.Message, "\n", " "))
					lines = append(lines, fmt.Sprintf("%s:%d:%d: %s: %s",
						displayPath,
						d.Range.Start.Line+1,
						d.Range.Start.Character+1,
						d.Severity.String(),
						msg,
					))
				}
			}
		}
		if len(lines) == 0 {
			return ""
		}
		if len(lines) > maxPostEditDiagnosticLines {
			remaining := len(lines) - maxPostEditDiagnosticLines
			lines = append(lines[:maxPostEditDiagnosticLines], fmt.Sprintf("... and %d more diagnostic(s)", remaining))
		}
		return strings.Join(lines, "\n")
	}
}
