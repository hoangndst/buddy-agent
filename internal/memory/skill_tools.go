package memory

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// SkillToolMetadata describes read-only and approval policy metadata for skill tools.
type SkillToolMetadata struct {
	ReadOnly         bool   `json:"readOnly"`
	RequiresApproval bool   `json:"requiresApproval"`
	ApprovalReason   string `json:"approvalReason,omitempty"`
}

// LoadSkillTool implements a read-only progressive-disclosure tool that loads
// the full instructions of a single skill on demand. It structurally satisfies
// internal/tools.Tool without introducing an import cycle.
type LoadSkillTool struct {
	mgr *Manager
}

// NewLoadSkillTool constructs a LoadSkillTool backed by mgr.
func NewLoadSkillTool(mgr *Manager) *LoadSkillTool {
	return &LoadSkillTool{mgr: mgr}
}

func (t *LoadSkillTool) Name() string {
	return "load_skill"
}

func (t *LoadSkillTool) Description() string {
	return "Load the full instructions for a procedural skill by name."
}

func (t *LoadSkillTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"name": map[string]any{
				"type":        "string",
				"description": "Name or slug of the skill to load.",
			},
		},
		"required": []string{"name"},
	}
}

func (t *LoadSkillTool) IsReadOnly() bool {
	return true
}

func (t *LoadSkillTool) RequiresApproval() bool {
	return false
}

func (t *LoadSkillTool) ApprovalMetadata() SkillToolMetadata {
	return SkillToolMetadata{
		ReadOnly:         true,
		RequiresApproval: false,
	}
}

func (t *LoadSkillTool) Execute(_ context.Context, args json.RawMessage) (string, error) {
	if t.mgr == nil {
		return "", fmt.Errorf("memory manager is not configured")
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(args, &req); err != nil {
		return "", fmt.Errorf("invalid arguments for load_skill: %w", err)
	}
	skill, err := t.mgr.LoadSkill(req.Name)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("# Skill: %s (%s)\n\n%s", skill.Name, skill.Path, skill.Content), nil
}

// ManageSkillTool implements a workspace skill management tool (list/load/save/delete)
// with approval metadata indicating mutating calls require confirmation.
// It structurally satisfies internal/tools.Tool without introducing an import cycle.
type ManageSkillTool struct {
	mgr *Manager
}

// NewManageSkillTool constructs a ManageSkillTool backed by mgr.
func NewManageSkillTool(mgr *Manager) *ManageSkillTool {
	return &ManageSkillTool{mgr: mgr}
}

func (t *ManageSkillTool) Name() string {
	return "manage_skill"
}

func (t *ManageSkillTool) Description() string {
	return "List, load, save, or delete workspace procedural skills."
}

func (t *ManageSkillTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"action": map[string]any{
				"type":        "string",
				"enum":        []string{"list", "load", "save", "delete"},
				"description": "Operation to perform on workspace skills.",
			},
			"name": map[string]any{
				"type":        "string",
				"description": "Skill name (required for load, save, delete).",
			},
			"content": map[string]any{
				"type":        "string",
				"description": "Skill markdown content (required for save).",
			},
		},
		"required": []string{"action"},
	}
}

func (t *ManageSkillTool) IsReadOnly() bool {
	return false
}

func (t *ManageSkillTool) RequiresApproval() bool {
	return true
}

func (t *ManageSkillTool) ApprovalMetadata() SkillToolMetadata {
	return SkillToolMetadata{
		ReadOnly:         false,
		RequiresApproval: true,
		ApprovalReason:   "Saving or deleting workspace skills modifies persistent agent instructions.",
	}
}

func (t *ManageSkillTool) Execute(_ context.Context, args json.RawMessage) (string, error) {
	if t.mgr == nil {
		return "", fmt.Errorf("memory manager is not configured")
	}
	var req struct {
		Action  string `json:"action"`
		Name    string `json:"name"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal(args, &req); err != nil {
		return "", fmt.Errorf("invalid arguments for manage_skill: %w", err)
	}

	switch strings.ToLower(strings.TrimSpace(req.Action)) {
	case "list":
		skills, err := t.mgr.ListSkills()
		if err != nil {
			return "", err
		}
		if len(skills) == 0 {
			return "No skills found.", nil
		}
		return FormatSkillIndex(skills), nil
	case "load":
		skill, err := t.mgr.LoadSkill(req.Name)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("# Skill: %s (%s)\n\n%s", skill.Name, skill.Path, skill.Content), nil
	case "save":
		if strings.TrimSpace(req.Content) == "" {
			return "", fmt.Errorf("skill content cannot be empty for save action")
		}
		if err := t.mgr.SaveSkill(req.Name, req.Content); err != nil {
			return "", err
		}
		return fmt.Sprintf("Saved skill %q.", req.Name), nil
	case "delete":
		if err := t.mgr.DeleteSkill(req.Name); err != nil {
			return "", err
		}
		return fmt.Sprintf("Deleted skill %q.", req.Name), nil
	default:
		return "", fmt.Errorf("unsupported action %q: expected list, load, save, or delete", req.Action)
	}
}
