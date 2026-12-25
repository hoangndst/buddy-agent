package provider

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/openai/openai-go"
	"github.com/openai/openai-go/option"
)

// FactoryConfig configures construction of any supported ModelProvider.
type FactoryConfig struct {
	// APIType selects the wire protocol: "anthropic", "gemini", "chat", "responses", "openai", or "auto".
	APIType          string
	BaseURL          string
	APIKey           string
	AnthropicVersion string
	IsLocal          bool
	HTTPClient       *http.Client
	// Retry, when non-nil, wraps the constructed provider in a RetryProvider.
	Retry *RetryPolicy
}

// NewProvider builds the appropriate ModelProvider based on APIType and BaseURL.
func NewProvider(cfg FactoryConfig) (ModelProvider, error) {
	apiType := strings.ToLower(strings.TrimSpace(cfg.APIType))
	if apiType == "" {
		apiType = "auto"
	}

	if apiType == "auto" {
		if detected := detectProtocolFromBaseURL(cfg.BaseURL); detected != "" {
			apiType = detected
		}
	}

	var prov ModelProvider
	switch apiType {
	case "anthropic":
		prov = NewAnthropicProvider(AnthropicConfig{
			BaseURL:    cfg.BaseURL,
			APIKey:     cfg.APIKey,
			Version:    cfg.AnthropicVersion,
			HTTPClient: cfg.HTTPClient,
		})
	case "gemini":
		prov = NewGeminiProvider(GeminiConfig{
			BaseURL:    cfg.BaseURL,
			APIKey:     cfg.APIKey,
			HTTPClient: cfg.HTTPClient,
		})
	case "chat", "responses", "openai", "auto":
		opts := make([]option.RequestOption, 0, 3)
		if cfg.APIKey != "" {
			opts = append(opts, option.WithAPIKey(cfg.APIKey))
		}
		if cfg.BaseURL != "" {
			opts = append(opts, option.WithBaseURL(cfg.BaseURL))
		}
		if cfg.HTTPClient != nil {
			opts = append(opts, option.WithHTTPClient(cfg.HTTPClient))
		}
		client := openai.NewClient(opts...)
		switch apiType {
		case "chat":
			prov = NewChatCompletionsProvider(&client)
		case "responses":
			prov = NewResponsesProvider(&client)
		default:
			prov = NewAutoProvider(
				NewChatCompletionsProvider(&client),
				NewResponsesProvider(&client),
				cfg.IsLocal,
			)
		}
	default:
		return nil, fmt.Errorf("unsupported provider api_type %q", cfg.APIType)
	}

	if cfg.Retry != nil {
		prov = NewRetryProvider(prov, *cfg.Retry)
	}
	return prov, nil
}

func detectProtocolFromBaseURL(rawURL string) string {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return ""
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	host := strings.ToLower(parsed.Hostname())
	switch {
	case host == "api.anthropic.com" || strings.HasSuffix(host, ".anthropic.com"):
		return "anthropic"
	case host == "generativelanguage.googleapis.com":
		return "gemini"
	default:
		return ""
	}
}
