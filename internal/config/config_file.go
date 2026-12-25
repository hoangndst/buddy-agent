package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	globalConfigRelPath     = ".buddy/config.json"
	projectConfigRelPath    = ".buddy/config.json"
	globalKeybindingsRelPath = ".buddy/keybindings.json"
)

// ModelProfile defines a named model/endpoint override stored in config.json.
type ModelProfile struct {
	Model           string `json:"model,omitempty"`
	APIType         string `json:"api_type,omitempty"`
	BaseURL         string `json:"base_url,omitempty"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
}

// FileConfig represents JSON settings loaded from ~/.buddy/config.json
// and/or .buddy/config.json.
type FileConfig struct {
	Model            string                  `json:"model,omitempty"`
	APIType          string                  `json:"api_type,omitempty"`
	BaseURL          string                  `json:"base_url,omitempty"`
	ReasoningEffort  string                  `json:"reasoning_effort,omitempty"`
	MaxContextTokens int                     `json:"max_context_tokens,omitempty"`
	Profiles         map[string]ModelProfile `json:"profiles,omitempty"`
}

// ApplyProfile applies the named profile's non-empty fields onto fc.
// It returns true if the profile existed.
func (fc *FileConfig) ApplyProfile(name string) bool {
	if fc == nil || strings.TrimSpace(name) == "" || len(fc.Profiles) == 0 {
		return false
	}
	p, ok := fc.Profiles[name]
	if !ok {
		return false
	}
	if p.Model != "" {
		fc.Model = p.Model
	}
	if p.APIType != "" {
		fc.APIType = p.APIType
	}
	if p.BaseURL != "" {
		fc.BaseURL = p.BaseURL
	}
	if p.ReasoningEffort != "" {
		fc.ReasoningEffort = p.ReasoningEffort
	}
	return true
}

// LoadFileConfig loads ~/.buddy/config.json and .buddy/config.json (project
// file confined via os.OpenRoot(workspaceDir)), merging project values over
// global values. Missing files are ignored.
func LoadFileConfig(workspaceDir, userHome string) (*FileConfig, error) {
	merged := &FileConfig{
		Profiles: make(map[string]ModelProfile),
	}

	if strings.TrimSpace(userHome) != "" {
		globalPath := filepath.Join(userHome, filepath.FromSlash(globalConfigRelPath))
		globalCfg, err := readConfigFile(globalPath)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("load global config (%s): %w", globalPath, err)
		}
		if globalCfg != nil {
			mergeFileConfig(merged, globalCfg)
		}
	}

	if strings.TrimSpace(workspaceDir) != "" {
		projCfg, err := readProjectConfigFile(workspaceDir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("load project config (%s): %w", filepath.Join(workspaceDir, filepath.FromSlash(projectConfigRelPath)), err)
		}
		if projCfg != nil {
			mergeFileConfig(merged, projCfg)
		}
	}

	return merged, nil
}

// LoadKeybindings loads optional ~/.buddy/keybindings.json as a map of action
// or key identifiers. Returns an empty map if the file does not exist or if
// userHome is empty.
func LoadKeybindings(userHome string) (map[string]string, error) {
	if strings.TrimSpace(userHome) == "" {
		return map[string]string{}, nil
	}
	path := filepath.Join(userHome, filepath.FromSlash(globalKeybindingsRelPath))
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]string{}, nil
		}
		return nil, fmt.Errorf("read keybindings (%s): %w", path, err)
	}
	var bindings map[string]string
	if err := json.Unmarshal(data, &bindings); err != nil {
		return nil, fmt.Errorf("invalid json in %s: %w", path, err)
	}
	if bindings == nil {
		bindings = map[string]string{}
	}
	return bindings, nil
}

func readConfigFile(path string) (*FileConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cfg FileConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("invalid json in %s: %w", path, err)
	}
	return &cfg, nil
}

func readProjectConfigFile(workspaceDir string) (*FileConfig, error) {
	root, err := os.OpenRoot(workspaceDir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()

	info, err := root.Lstat(projectConfigRelPath)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("project config must be a regular file")
	}
	data, err := root.ReadFile(projectConfigRelPath)
	if err != nil {
		return nil, err
	}
	var cfg FileConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("invalid json: %w", err)
	}
	return &cfg, nil
}

func mergeFileConfig(dst, src *FileConfig) {
	if src.Model != "" {
		dst.Model = src.Model
	}
	if src.APIType != "" {
		dst.APIType = src.APIType
	}
	if src.BaseURL != "" {
		dst.BaseURL = src.BaseURL
	}
	if src.ReasoningEffort != "" {
		dst.ReasoningEffort = src.ReasoningEffort
	}
	if src.MaxContextTokens > 0 {
		dst.MaxContextTokens = src.MaxContextTokens
	}
	if len(src.Profiles) > 0 {
		if dst.Profiles == nil {
			dst.Profiles = make(map[string]ModelProfile, len(src.Profiles))
		}
		for name, profile := range src.Profiles {
			dst.Profiles[name] = profile
		}
	}
}
