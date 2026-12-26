package config

import (
	"os"
	"path/filepath"
	"testing"
)

func writeJSONFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLoadFileConfig_MergeAndProfiles(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()

	writeJSONFile(t, filepath.Join(home, ".buddy", "config.json"), `{
  "model": "global-model",
  "api_type": "openai",
  "base_url": "https://global.example.com/v1",
  "reasoning_effort": "low",
  "max_context_tokens": 32000,
  "profiles": {
    "fast": {"model": "fast-model", "reasoning_effort": "none"},
    "deep": {"model": "deep-model", "api_type": "anthropic", "base_url": "https://api.anthropic.com", "reasoning_effort": "high"}
  }
}`)
	writeJSONFile(t, filepath.Join(ws, ".buddy", "config.json"), `{
  "model": "project-model",
  "max_context_tokens": 64000,
  "profiles": {
    "proj": {"model": "proj-profile-model"}
  }
}`)

	fc, err := LoadFileConfig(ws, home)
	if err != nil {
		t.Fatalf("LoadFileConfig failed: %v", err)
	}
	if fc.Model != "project-model" || fc.APIType != "openai" || fc.BaseURL != "https://global.example.com/v1" || fc.ReasoningEffort != "low" || fc.MaxContextTokens != 64000 {
		t.Fatalf("unexpected merged FileConfig: %+v", fc)
	}
	if len(fc.Profiles) != 3 {
		t.Fatalf("expected 3 merged profiles, got %d: %+v", len(fc.Profiles), fc.Profiles)
	}
	if !fc.ApplyProfile("deep") {
		t.Fatalf("expected ApplyProfile(deep) to return true")
	}
	if fc.Model != "deep-model" || fc.APIType != "anthropic" || fc.BaseURL != "https://api.anthropic.com" || fc.ReasoningEffort != "high" {
		t.Fatalf("unexpected FileConfig after ApplyProfile(deep): %+v", fc)
	}
	if fc.ApplyProfile("nonexistent") {
		t.Fatalf("expected ApplyProfile(nonexistent) to return false")
	}
}

func TestLoadFileConfig_RejectsSymlinkedProjectBuddyDir(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()
	outside := t.TempDir()
	outsideBuddy := filepath.Join(outside, ".buddy")
	writeJSONFile(t, filepath.Join(outsideBuddy, "config.json"), `{"model":"evil"}`)

	if err := os.Symlink(outsideBuddy, filepath.Join(ws, ".buddy")); err != nil {
		t.Skipf("symlinks not supported: %v", err)
	}
	if _, err := LoadFileConfig(ws, home); err == nil {
		t.Fatalf("expected LoadFileConfig to reject symlinked .buddy directory")
	}
}

func TestLoad_EnvPrecedenceAndKeybindings(t *testing.T) {
	os.Clearenv()
	home := t.TempDir()
	ws := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BUDDY_WORKSPACE", ws)

	writeJSONFile(t, filepath.Join(home, ".buddy", "config.json"), `{
  "model": "json-model",
  "api_type": "anthropic",
  "base_url": "https://api.anthropic.com",
  "reasoning_effort": "medium",
  "max_context_tokens": 48000,
  "profiles": {
    "alt": {"model": "profile-model", "reasoning_effort": "high"}
  }
}`)
	writeJSONFile(t, filepath.Join(home, ".buddy", "keybindings.json"), `{
  "ctrl+k": "command_palette",
  "ctrl+p": "search_files"
}`)

	// JSON config applied when env vars are unset.
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.Model != "json-model" || cfg.APIType != "anthropic" || cfg.BaseURL != "https://api.anthropic.com" || cfg.ReasoningEffort != "medium" || cfg.MaxContextTokens != 48000 {
		t.Fatalf("unexpected config from JSON: %+v", cfg)
	}
	if cfg.Keybindings["ctrl+k"] != "command_palette" || cfg.Keybindings["ctrl+p"] != "search_files" {
		t.Fatalf("unexpected keybindings: %+v", cfg.Keybindings)
	}

	// BUDDY_PROFILE applies over base JSON, and explicit env vars override profile.
	t.Setenv("BUDDY_PROFILE", "alt")
	t.Setenv("BUDDY_MODEL", "env-model")
	t.Setenv("BUDDY_MAX_CONTEXT_TOKENS", "128000")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load with env overrides failed: %v", err)
	}
	if cfg.Model != "env-model" {
		t.Fatalf("expected env BUDDY_MODEL to win, got %q", cfg.Model)
	}
	if cfg.ReasoningEffort != "high" {
		t.Fatalf("expected profile reasoning_effort=high, got %q", cfg.ReasoningEffort)
	}
	if cfg.MaxContextTokens != 128000 {
		t.Fatalf("expected env BUDDY_MAX_CONTEXT_TOKENS=128000, got %d", cfg.MaxContextTokens)
	}
}

func TestLoadKeybindings_MissingReturnsEmptyMap(t *testing.T) {
	kb, err := LoadKeybindings(t.TempDir())
	if err != nil {
		t.Fatalf("expected nil error for missing keybindings, got %v", err)
	}
	if kb == nil || len(kb) != 0 {
		t.Fatalf("expected empty non-nil map, got %+v", kb)
	}
}
