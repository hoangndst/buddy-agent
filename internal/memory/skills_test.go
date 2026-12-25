package memory

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProgressiveSkills_LegacyAndFolderBased(t *testing.T) {
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, "skills", "deploy-app"), 0755); err != nil {
		t.Fatal(err)
	}

	// Folder-based skill with YAML frontmatter
	folderSkill := `---
name: deploy-app
description: "Deploy the service safely to staging or production"
---

# Deploy App

SECRET_BODY_DEPLOY_MARKER
Step 1: run tests.
`
	if err := os.WriteFile(filepath.Join(ws, "skills", "deploy-app", "SKILL.md"), []byte(folderSkill), 0644); err != nil {
		t.Fatal(err)
	}

	// Legacy skill without frontmatter (fallback to first heading)
	legacySkill := `# Database Migrations

SECRET_BODY_MIGRATE_MARKER
Always back up before migrating.
`
	if err := os.WriteFile(filepath.Join(ws, "skills", "db-migrate.md"), []byte(legacySkill), 0644); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(ws)

	// LoadSystemPrompt must inject compact index, NOT full skill bodies.
	prompt, err := mgr.LoadSystemPrompt()
	if err != nil {
		t.Fatalf("LoadSystemPrompt failed: %v", err)
	}
	if !strings.Contains(prompt, "deploy-app") || !strings.Contains(prompt, "Deploy the service safely") {
		t.Fatalf("expected deploy-app index entry in prompt, got:\n%s", prompt)
	}
	if !strings.Contains(prompt, "db-migrate") || !strings.Contains(prompt, "Database Migrations") {
		t.Fatalf("expected db-migrate index entry in prompt, got:\n%s", prompt)
	}
	if strings.Contains(prompt, "SECRET_BODY_DEPLOY_MARKER") || strings.Contains(prompt, "SECRET_BODY_MIGRATE_MARKER") {
		t.Fatalf("system prompt must not inline full skill bodies:\n%s", prompt)
	}

	// ListSkills returns metadata without content.
	list, err := mgr.ListSkills()
	if err != nil {
		t.Fatalf("ListSkills failed: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("expected 2 skills, got %d", len(list))
	}
	for _, s := range list {
		if s.Content != "" {
			t.Errorf("ListSkills should omit Content for %q", s.Name)
		}
	}

	// LoadSkill fetches full body on demand.
	loaded, err := mgr.LoadSkill("deploy-app")
	if err != nil {
		t.Fatalf("LoadSkill failed: %v", err)
	}
	if !strings.Contains(loaded.Content, "SECRET_BODY_DEPLOY_MARKER") {
		t.Fatalf("expected full body in LoadSkill result, got %q", loaded.Content)
	}
	if loaded.Path != "skills/deploy-app/SKILL.md" {
		t.Fatalf("unexpected path: %q", loaded.Path)
	}

	// Reject traversal in LoadSkill.
	if _, err := mgr.LoadSkill("../secret"); err == nil {
		t.Fatalf("expected traversal error")
	}
}

func TestSkillTools_LoadAndManage(t *testing.T) {
	ws := t.TempDir()
	mgr := NewManager(ws)

	loadTool := NewLoadSkillTool(mgr)
	if !loadTool.IsReadOnly() || loadTool.RequiresApproval() {
		t.Fatalf("load_skill must be read-only without approval")
	}

	manageTool := NewManageSkillTool(mgr)
	if manageTool.IsReadOnly() || !manageTool.RequiresApproval() {
		t.Fatalf("manage_skill must require approval and not be read-only")
	}
	if !manageTool.ApprovalMetadata().RequiresApproval {
		t.Fatalf("expected ApprovalMetadata().RequiresApproval = true")
	}

	// Save via manage_skill
	saveArgs, _ := json.Marshal(map[string]string{
		"action":  "save",
		"name":    "lint-check",
		"content": "---\nname: lint-check\ndescription: Run linters\n---\n\nRun golangci-lint.",
	})
	if _, err := manageTool.Execute(context.Background(), saveArgs); err != nil {
		t.Fatalf("manage_skill save failed: %v", err)
	}

	// Load via load_skill
	loadArgs, _ := json.Marshal(map[string]string{"name": "lint-check"})
	out, err := loadTool.Execute(context.Background(), loadArgs)
	if err != nil {
		t.Fatalf("load_skill failed: %v", err)
	}
	if !strings.Contains(out, "Run golangci-lint.") {
		t.Fatalf("unexpected load_skill output: %q", out)
	}

	// Delete via manage_skill
	delArgs, _ := json.Marshal(map[string]string{"action": "delete", "name": "lint-check"})
	if _, err := manageTool.Execute(context.Background(), delArgs); err != nil {
		t.Fatalf("manage_skill delete failed: %v", err)
	}

	if _, err := mgr.LoadSkill("lint-check"); err == nil {
		t.Fatalf("expected deleted skill to be gone")
	}
}
