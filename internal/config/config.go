// Package config manages runtime configuration loading from environment variables and .env files.
package config

import (
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/joho/godotenv"
)

const (
	// DefaultRemoteContextTokens is the default context limit for cloud endpoints.
	DefaultRemoteContextTokens = 64000
	// DefaultLocalContextTokens is the default context limit for local/loopback endpoints to protect GPU VRAM.
	DefaultLocalContextTokens = 16384
)

// Config holds runtime configuration for buddy-agent.
type Config struct {
	BaseURL          string
	APIKey           string
	Model            string
	APIType          string
	ReasoningEffort  string
	MaxSteps         int
	MaxOutputChars   int
	MaxContextTokens int
	WorkingTailSize  int
	WorkspaceDir     string
	DBPath           string
	Debug            bool
	IsLocal          bool
	Profiles         map[string]ModelProfile
	Keybindings      map[string]string
}

// Load loads configuration from environment variables, optionally reading from .env if present.
// Precedence: env vars > project .buddy/config.json > global ~/.buddy/config.json > defaults.
func Load() (*Config, error) {
	_ = godotenv.Load()

	workspace := getEnv("BUDDY_WORKSPACE", ".")
	absWorkspace, err := filepath.Abs(workspace)
	if err != nil {
		absWorkspace = workspace
	}

	userHome, _ := os.UserHomeDir()
	fileCfg, err := LoadFileConfig(absWorkspace, userHome)
	if err != nil {
		return nil, err
	}
	if profileName := strings.TrimSpace(os.Getenv("BUDDY_PROFILE")); profileName != "" {
		fileCfg.ApplyProfile(profileName)
	}
	keybindings, err := LoadKeybindings(userHome)
	if err != nil {
		return nil, err
	}

	rawSteps := strings.TrimSpace(os.Getenv("BUDDY_MAX_STEPS"))
	if rawSteps == "" {
		rawSteps = "0"
	}
	maxSteps, err := strconv.Atoi(rawSteps)
	if err != nil || maxSteps < 0 {
		maxSteps = 30
	}

	maxOutputChars, err := strconv.Atoi(getEnv("BUDDY_MAX_OUTPUT_CHARS", "10000"))
	if err != nil || maxOutputChars <= 0 {
		maxOutputChars = 10000
	}

	defaultModel := "qwen2.5-coder:7b"
	if fileCfg.Model != "" {
		defaultModel = fileCfg.Model
	}
	model := getEnv("BUDDY_MODEL", defaultModel)

	defaultAPIType := "auto"
	if fileCfg.APIType != "" {
		defaultAPIType = fileCfg.APIType
	}
	apiType := strings.ToLower(strings.TrimSpace(getEnv("BUDDY_API_TYPE", defaultAPIType)))
	switch apiType {
	case "auto", "chat", "responses", "openai", "anthropic", "gemini":
	default:
		apiType = "auto"
	}

	explicitBuddyKey := getEnv("BUDDY_API_KEY", "")
	openaiKey := getEnv("OPENAI_API_KEY", "")
	anthropicKey := getEnv("ANTHROPIC_API_KEY", "")
	geminiKey := getEnv("GEMINI_API_KEY", getEnv("GOOGLE_API_KEY", ""))

	defaultAPIKey := openaiKey
	switch apiType {
	case "anthropic":
		defaultAPIKey = anthropicKey
	case "gemini":
		defaultAPIKey = geminiKey
	case "auto":
		if explicitBuddyKey == "" && openaiKey == "" {
			switch {
			case anthropicKey != "":
				apiType = "anthropic"
				defaultAPIKey = anthropicKey
			case geminiKey != "":
				apiType = "gemini"
				defaultAPIKey = geminiKey
			}
		}
	}

	defaultBaseURL := "http://localhost:11434/v1"
	switch apiType {
	case "anthropic":
		defaultBaseURL = "https://api.anthropic.com"
	case "gemini":
		defaultBaseURL = "https://generativelanguage.googleapis.com"
	}
	if fileCfg.BaseURL != "" {
		defaultBaseURL = fileCfg.BaseURL
	}
	baseURL := getEnv("BUDDY_BASE_URL", getEnv("OPENAI_BASE_URL", defaultBaseURL))

	apiKey := explicitBuddyKey
	if apiKey == "" {
		apiKey = defaultAPIKey
	}

	defaultEffort := fileCfg.ReasoningEffort
	reasoningEffort := strings.ToLower(strings.TrimSpace(getEnv("BUDDY_REASONING_EFFORT", defaultEffort)))
	switch reasoningEffort {
	case "none", "low", "medium", "high":
	default:
		reasoningEffort = ""
	}

	maxContextTokens := resolveContextCeiling(os.Getenv("BUDDY_MAX_CONTEXT_TOKENS"), baseURL)
	if strings.TrimSpace(os.Getenv("BUDDY_MAX_CONTEXT_TOKENS")) == "" && fileCfg.MaxContextTokens > 0 {
		maxContextTokens = fileCfg.MaxContextTokens
	}

	workingTailSize, err := strconv.Atoi(getEnv("BUDDY_WORKING_TAIL_SIZE", "5"))
	if err != nil || workingTailSize <= 0 {
		workingTailSize = 5
	}

	dbPath := strings.TrimSpace(getEnv("BUDDY_DB_PATH", ""))

	debug, _ := strconv.ParseBool(getEnv("BUDDY_DEBUG", "false"))
	isLocal := IsLocalEndpoint(baseURL)

	return &Config{
		BaseURL:          baseURL,
		APIKey:           apiKey,
		Model:            model,
		APIType:          apiType,
		ReasoningEffort:  reasoningEffort,
		MaxSteps:         maxSteps,
		MaxOutputChars:   maxOutputChars,
		MaxContextTokens: maxContextTokens,
		WorkingTailSize:  workingTailSize,
		WorkspaceDir:     absWorkspace,
		DBPath:           dbPath,
		Debug:            debug,
		IsLocal:          isLocal,
		Profiles:         fileCfg.Profiles,
		Keybindings:      keybindings,
	}, nil
}

// resolveContextCeiling determines the baseline context window ceiling.
// Explicit BUDDY_MAX_CONTEXT_TOKENS takes absolute precedence if defined and > 0.
// Otherwise, local loopbacks/Ollama ports default to 16,384 tokens, and remote endpoints default to 64,000.
func resolveContextCeiling(envVal, baseURL string) int {
	if envVal != "" {
		if tokens, err := strconv.Atoi(envVal); err == nil && tokens > 0 {
			return tokens
		}
	}
	if IsLocalEndpoint(baseURL) {
		return DefaultLocalContextTokens
	}
	return DefaultRemoteContextTokens
}

// IsLocalEndpoint checks whether a base URL points to a local machine or Ollama daemon.
func IsLocalEndpoint(rawURL string) bool {
	if rawURL == "" {
		return false
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		lower := strings.ToLower(rawURL)
		return strings.Contains(lower, "localhost") || strings.Contains(lower, "127.0.0.1") || strings.Contains(lower, "::1") || strings.Contains(lower, "11434")
	}

	host := parsed.Hostname()
	port := parsed.Port()

	if port == "11434" {
		return true
	}

	if strings.EqualFold(host, "localhost") {
		return true
	}

	ip := net.ParseIP(host)
	if ip != nil && (ip.IsLoopback() || ip.IsUnspecified()) {
		return true
	}

	return false
}

func getEnv(key, defaultVal string) string {
	if val, ok := os.LookupEnv(key); ok && val != "" {
		return val
	}
	return defaultVal
}
