package tui

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const preferencesFileName = "preferences.json"

// Preferences stores user-level TUI preferences persisted under ~/.buddy/preferences.json.
type Preferences struct {
	Theme string `json:"theme,omitempty"`
}

// PreferencesPath returns the canonical path to ~/.buddy/preferences.json under home.
func PreferencesPath(home string) string {
	if strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Join(home, ".buddy", preferencesFileName)
}

// LoadThemePreference loads the persisted theme name from ~/.buddy/preferences.json.
// When NO_COLOR is set in the environment, it returns "mono" so color preferences
// never override NO_COLOR.
func LoadThemePreference(home string) string {
	if os.Getenv("NO_COLOR") != "" {
		return "mono"
	}
	path := PreferencesPath(home)
	if path == "" {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var prefs Preferences
	if err := json.Unmarshal(data, &prefs); err != nil {
		return ""
	}
	name := strings.ToLower(strings.TrimSpace(prefs.Theme))
	if _, ok := ThemePresetByName(name); !ok {
		return ""
	}
	return name
}

// ApplySavedTheme loads the saved theme preference (respecting NO_COLOR) and applies it.
func ApplySavedTheme(home string) {
	if os.Getenv("NO_COLOR") != "" {
		SetTheme("mono")
		return
	}
	if theme := LoadThemePreference(home); theme != "" {
		SetTheme(theme)
	}
}

// SaveThemePreference atomically writes the selected theme to ~/.buddy/preferences.json
// with 0600 permissions.
func SaveThemePreference(home, theme string) error {
	if strings.TrimSpace(home) == "" {
		return errors.New("home directory is required")
	}
	name := strings.ToLower(strings.TrimSpace(theme))
	if _, ok := ThemePresetByName(name); !ok {
		return fmt.Errorf("unknown theme %q", theme)
	}
	dir := filepath.Join(home, ".buddy")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create preferences directory: %w", err)
	}
	path := filepath.Join(dir, preferencesFileName)
	var prefs Preferences
	if existing, err := os.ReadFile(path); err == nil && len(strings.TrimSpace(string(existing))) > 0 {
		_ = json.Unmarshal(existing, &prefs)
	}
	prefs.Theme = name
	encoded, err := json.MarshalIndent(prefs, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal preferences: %w", err)
	}
	encoded = append(encoded, '\n')

	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return fmt.Errorf("generate temp filename nonce: %w", err)
	}
	tmpPath := filepath.Join(dir, fmt.Sprintf(".%s.tmp-%d-%s", preferencesFileName, os.Getpid(), hex.EncodeToString(nonce[:])))
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create temp preferences file: %w", err)
	}
	if _, err := f.Write(encoded); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("write preferences file: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("sync preferences file: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close preferences file: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("rename preferences file: %w", err)
	}
	return nil
}
