package mcp

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// PromptArgument describes a single argument accepted by an MCP prompt template.
type PromptArgument struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Required    bool   `json:"required,omitempty"`
}

// PromptInfo describes a prompt template exposed by an active MCP server.
type PromptInfo struct {
	Server      string           `json:"server"`
	Name        string           `json:"name"`
	Title       string           `json:"title,omitempty"`
	Description string           `json:"description,omitempty"`
	Arguments   []PromptArgument `json:"arguments,omitempty"`
}

// ListPrompts queries all active MCP server sessions for exposed prompts
// via prompts/list. Servers that do not advertise prompt support are skipped.
func (m *ClientManager) ListPrompts(ctx context.Context) ([]PromptInfo, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	m.mu.RLock()
	if m.closed {
		m.mu.RUnlock()
		return nil, ErrServerUnavailable
	}
	sessions := make(map[string]*mcp.ClientSession, len(m.sessions))
	for name, s := range m.sessions {
		sessions[name] = s
	}
	m.mu.RUnlock()

	var prompts []PromptInfo
	var firstErr error
	for serverName, session := range sessions {
		if session == nil {
			continue
		}
		if initRes := session.InitializeResult(); initRes != nil && initRes.Capabilities != nil && initRes.Capabilities.Prompts == nil {
			continue
		}
		res, err := session.ListPrompts(ctx, nil)
		if err != nil {
			if isMethodNotFoundErr(err) {
				continue
			}
			if firstErr == nil {
				firstErr = fmt.Errorf("list prompts from %q: %w", serverName, err)
			}
			continue
		}
		if res == nil {
			continue
		}
		for _, p := range res.Prompts {
			if p == nil {
				continue
			}
			info := PromptInfo{
				Server:      serverName,
				Name:        p.Name,
				Title:       p.Title,
				Description: p.Description,
			}
			if len(p.Arguments) > 0 {
				info.Arguments = make([]PromptArgument, 0, len(p.Arguments))
				for _, a := range p.Arguments {
					if a == nil {
						continue
					}
					info.Arguments = append(info.Arguments, PromptArgument{
						Name:        a.Name,
						Description: a.Description,
						Required:    a.Required,
					})
				}
			}
			prompts = append(prompts, info)
		}
	}

	sort.Slice(prompts, func(i, j int) bool {
		if prompts[i].Server != prompts[j].Server {
			return prompts[i].Server < prompts[j].Server
		}
		return prompts[i].Name < prompts[j].Name
	})

	if len(prompts) == 0 && firstErr != nil {
		return nil, firstErr
	}
	return prompts, nil
}

// GetPrompt fetches a rendered prompt template from the specified MCP server
// via prompts/get.
func (m *ClientManager) GetPrompt(ctx context.Context, server, name string, args map[string]string) (*mcp.GetPromptResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	m.mu.RLock()
	session, ok := m.sessions[server]
	isClosed := m.closed
	m.mu.RUnlock()

	if isClosed {
		return nil, ErrServerUnavailable
	}
	if !ok || session == nil {
		return nil, fmt.Errorf("%w: %s", ErrServerUnavailable, server)
	}

	return session.GetPrompt(ctx, &mcp.GetPromptParams{
		Name:      name,
		Arguments: args,
	})
}

func isMethodNotFoundErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "method not found") || strings.Contains(msg, "-32601")
}
