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
	Theme      string            `json:"theme,omitempty"`
	VimMode    bool              `json:"vim_mode,omitempty"`
	Statusline *StatuslineConfig `json:"statusline,omitempty"`
}

// PreferencesPath returns the canonical path to ~/.buddy/preferences.json under home.
func PreferencesPath(home string) string {
	if strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Join(home, ".buddy", preferencesFileName)
}

// LoadPreferences loads all persisted TUI preferences from ~/.buddy/preferences.json.
// Missing or corrupt files return a zero-value Preferences struct.
func LoadPreferences(home string) Preferences {
	path := PreferencesPath(home)
	if path == "" {
		return Preferences{}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Preferences{}
	}
	var prefs Preferences
	if err := json.Unmarshal(data, &prefs); err != nil {
		return Preferences{}
	}
	return prefs
}

// LoadThemePreference loads the persisted theme name from ~/.buddy/preferences.json.
// When NO_COLOR is set in the environment, it returns "mono" so color preferences
// never override NO_COLOR.
func LoadThemePreference(home string) string {
	if os.Getenv("NO_COLOR") != "" {
		return "mono"
	}
	prefs := LoadPreferences(home)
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
	return updatePreferences(home, func(p *Preferences) {
		p.Theme = name
	})
}

// SaveVimModePreference atomically persists the VimMode toggle to ~/.buddy/preferences.json.
func SaveVimModePreference(home string, enabled bool) error {
	if strings.TrimSpace(home) == "" {
		return errors.New("home directory is required")
	}
	return updatePreferences(home, func(p *Preferences) {
		p.VimMode = enabled
	})
}

// SaveStatuslinePreference atomically persists the StatuslineConfig to ~/.buddy/preferences.json.
func SaveStatuslinePreference(home string, cfg StatuslineConfig) error {
	if strings.TrimSpace(home) == "" {
		return errors.New("home directory is required")
	}
	cp := cfg
	return updatePreferences(home, func(p *Preferences) {
		p.Statusline = &cp
	})
}

// SavePreferences atomically writes the full Preferences struct to ~/.buddy/preferences.json.
func SavePreferences(home string, prefs Preferences) error {
	if strings.TrimSpace(home) == "" {
		return errors.New("home directory is required")
	}
	if name := strings.ToLower(strings.TrimSpace(prefs.Theme)); name != "" {
		if _, ok := ThemePresetByName(name); !ok {
			return fmt.Errorf("unknown theme %q", prefs.Theme)
		}
		prefs.Theme = name
	}
	return writePreferencesAtomic(home, prefs)
}

func updatePreferences(home string, mutate func(*Preferences)) error {
	prefs := LoadPreferences(home)
	mutate(&prefs)
	return writePreferencesAtomic(home, prefs)
}

func writePreferencesAtomic(home string, prefs Preferences) error {
	dir := filepath.Join(home, ".buddy")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create preferences directory: %w", err)
	}
	path := filepath.Join(dir, preferencesFileName)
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
