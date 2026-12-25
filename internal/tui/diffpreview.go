package tui

import (
	"encoding/json"
	"strings"
)

const maxDiffPreviewLines = 16

// synthesizeToolDiff creates a compact unified-diff preview for edit_file, write_file, or apply_patch tool arguments.
func synthesizeToolDiff(tool, argumentsJSON string) string {
	if argumentsJSON == "" {
		return ""
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(argumentsJSON), &args); err != nil || args == nil {
		return ""
	}
	switch tool {
	case "apply_patch":
		if diff := synthesizeApplyPatchFiles(args); diff != "" {
			return diff
		}
		for _, key := range []string{"patch", "diff", "content"} {
			if patch, ok := args[key].(string); ok && strings.TrimSpace(patch) != "" {
				return patch
			}
		}
	case "edit_file":
		path := firstStringArg(args, "path", "file_path", "file")
		oldText := firstStringArg(args, "old_string", "old_text", "search", "target", "old")
		newText := firstStringArg(args, "new_string", "new_text", "replace", "replacement", "new")
		if oldText == "" && newText == "" {
			return ""
		}
		var b strings.Builder
		if path == "" {
			path = "file"
		}
		b.WriteString("--- a/" + safeLine(path) + "\n")
		b.WriteString("+++ b/" + safeLine(path) + "\n")
		b.WriteString("@@ edit @@\n")
		if oldText != "" {
			for _, line := range strings.Split(strings.TrimSuffix(oldText, "\n"), "\n") {
				b.WriteString("-" + line + "\n")
			}
		}
		if newText != "" {
			for _, line := range strings.Split(strings.TrimSuffix(newText, "\n"), "\n") {
				b.WriteString("+" + line + "\n")
			}
		}
		return strings.TrimSuffix(b.String(), "\n")
	case "write_file":
		path := firstStringArg(args, "path", "file_path", "file")
		content := firstStringArg(args, "content", "text", "body")
		if content == "" {
			return ""
		}
		if path == "" {
			path = "file"
		}
		var b strings.Builder
		b.WriteString("--- /dev/null\n")
		b.WriteString("+++ b/" + safeLine(path) + "\n")
		b.WriteString("@@ new file @@\n")
		for _, line := range strings.Split(strings.TrimSuffix(content, "\n"), "\n") {
			b.WriteString("+" + line + "\n")
		}
		return strings.TrimSuffix(b.String(), "\n")
	}
	return ""
}

func synthesizeApplyPatchFiles(args map[string]any) string {
	rawFiles, ok := args["files"].([]any)
	if !ok || len(rawFiles) == 0 {
		return ""
	}
	var b strings.Builder
	for i, item := range rawFiles {
		fileMap, ok := item.(map[string]any)
		if !ok || fileMap == nil {
			continue
		}
		path := firstStringArg(fileMap, "path", "file_path", "file")
		if path == "" {
			path = "file"
		}
		action := strings.ToLower(firstStringArg(fileMap, "action"))
		if i > 0 && b.Len() > 0 {
			b.WriteString("\n")
		}
		switch action {
		case "create":
			b.WriteString("--- /dev/null\n")
			b.WriteString("+++ b/" + safeLine(path) + "\n")
			b.WriteString("@@ new file @@\n")
			content := firstStringArg(fileMap, "content", "text", "body")
			if content != "" {
				for _, line := range strings.Split(strings.TrimSuffix(content, "\n"), "\n") {
					b.WriteString("+" + line + "\n")
				}
			}
		case "delete":
			b.WriteString("--- a/" + safeLine(path) + "\n")
			b.WriteString("+++ /dev/null\n")
			b.WriteString("@@ deleted file @@\n")
		default:
			b.WriteString("--- a/" + safeLine(path) + "\n")
			b.WriteString("+++ b/" + safeLine(path) + "\n")
			if hunks, ok := fileMap["hunks"].([]any); ok {
				for _, rawHunk := range hunks {
					hunk, ok := rawHunk.(map[string]any)
					if !ok || hunk == nil {
						continue
					}
					target := firstStringArg(hunk, "target", "old_string", "old_text", "search")
					replacement := firstStringArg(hunk, "replacement", "new_string", "new_text", "replace")
					if target == "" && replacement == "" {
						continue
					}
					b.WriteString("@@ edit @@\n")
					if target != "" {
						for _, line := range strings.Split(strings.TrimSuffix(target, "\n"), "\n") {
							b.WriteString("-" + line + "\n")
						}
					}
					if replacement != "" {
						for _, line := range strings.Split(strings.TrimSuffix(replacement, "\n"), "\n") {
							b.WriteString("+" + line + "\n")
						}
					}
				}
			}
		}
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func firstStringArg(args map[string]any, keys ...string) string {
	for _, key := range keys {
		if val, ok := args[key].(string); ok && val != "" {
			return val
		}
	}
	return ""
}

func isDiffTool(tool string) bool {
	switch tool {
	case "edit_file", "write_file", "apply_patch":
		return true
	default:
		return false
	}
}

func looksLikeUnifiedDiff(text string) bool {
	lines := strings.Split(text, "\n")
	for _, line := range lines[:min(len(lines), 12)] {
		if strings.HasPrefix(line, "@@ ") || strings.HasPrefix(line, "--- ") || strings.HasPrefix(line, "+++ ") {
			return true
		}
	}
	return false
}
