package provider

import (
	"context"
	"sync/atomic"
)

const (
	latchUnset     int32 = 0
	latchChat      int32 = 1
	latchResponses int32 = 2
)

const (
	reasoningModeNormal int32 = 0
	reasoningModeNone   int32 = 1 // Endpoint requires explicit reasoning_effort: "none" for tools
	reasoningModeOmit   int32 = 2 // Endpoint rejects reasoning_effort as unknown parameter; omit entirely
)

// AutoProvider manages automatic capability negotiation and diagnostic escalation between
// ChatCompletionsProvider and ResponsesProvider.
type AutoProvider struct {
	chat          *ChatCompletionsProvider
	responses     *ResponsesProvider
	isLocal       bool
	latch         int32
	reasoningMode int32
}

// NewAutoProvider creates an AutoProvider instance.
func NewAutoProvider(chat *ChatCompletionsProvider, responses *ResponsesProvider, isLocal bool) *AutoProvider {
	p := &AutoProvider{
		chat:      chat,
		responses: responses,
		isLocal:   isLocal,
	}
	if isLocal {
		atomic.StoreInt32(&p.latch, latchChat)
	}
	return p
}

// Protocol returns the active latched protocol ("chat", "responses", or "auto" if unlatched).
func (p *AutoProvider) Protocol() string {
	l := atomic.LoadInt32(&p.latch)
	switch l {
	case latchResponses:
		return "responses"
	case latchChat:
		return "chat"
	default:
		return "auto"
	}
}

// Generate executes an LLM generation turn with diagnostic capability escalation.
func (p *AutoProvider) Generate(ctx context.Context, req GenerateRequest) (*GenerateResponse, error) {
	currentLatch := atomic.LoadInt32(&p.latch)

	// If already latched to responses, delegate directly
	if currentLatch == latchResponses {
		return p.responses.Generate(ctx, req)
	}

	// Apply persisted reasoning sanitization if previously latched
	mode := atomic.LoadInt32(&p.reasoningMode)
	switch mode {
	case reasoningModeNone:
		req.ReasoningEffort = "none"
	case reasoningModeOmit:
		req.ReasoningEffort = ""
	}

	// If already latched to chat, delegate directly
	if currentLatch == latchChat {
		resp, err := p.chat.Generate(ctx, req)
		if err != nil {
			kind := ParseCapabilityError(err)
			if kind == CapabilityErrorReasoningConflict {
				atomic.StoreInt32(&p.reasoningMode, reasoningModeNone)
				sanitizedReq := req
				sanitizedReq.ReasoningEffort = "none"
				return p.chat.Generate(ctx, sanitizedReq)
			}
			if kind == CapabilityErrorParamRejected {
				atomic.StoreInt32(&p.reasoningMode, reasoningModeOmit)
				sanitizedReq := req
				sanitizedReq.ReasoningEffort = ""
				return p.chat.Generate(ctx, sanitizedReq)
			}
		}
		return resp, err
	}

	// Unlatched remote endpoint: default to chat completions (eliminating 404 probing on standard gateways)
	resp, err := p.chat.Generate(ctx, req)
	if err == nil {
		// Only latch chat when tools were executed and succeeded, ensuring that a pure conversational Turn 1
		// does not prematurely lock the latch if Turn 2 needs tool escalation on Azure
		if len(req.Tools) > 0 {
			atomic.CompareAndSwapInt32(&p.latch, latchUnset, latchChat)
		}
		return resp, nil
	}

	// Check for capability conflict
	kind := ParseCapabilityError(err)
	if kind == CapabilityErrorReasoningConflict {
		// Diagnostic escalation to Responses API
		respResp, respErr := p.responses.Generate(ctx, req)
		if respErr == nil {
			atomic.StoreInt32(&p.latch, latchResponses)
			return respResp, nil
		}
		// If Responses API is unsupported (404/405), downgrade to chat with reasoning_effort: "none"
		if ParseCapabilityError(respErr) == CapabilityErrorEndpointUnsupported {
			atomic.StoreInt32(&p.latch, latchChat)
			atomic.StoreInt32(&p.reasoningMode, reasoningModeNone)
			sanitizedReq := req
			sanitizedReq.ReasoningEffort = "none"
			return p.chat.Generate(ctx, sanitizedReq)
		}
		return nil, respErr
	}

	if kind == CapabilityErrorParamRejected {
		// Endpoint rejects reasoning_effort as unknown parameter: omit parameter entirely
		atomic.StoreInt32(&p.latch, latchChat)
		atomic.StoreInt32(&p.reasoningMode, reasoningModeOmit)
		sanitizedReq := req
		sanitizedReq.ReasoningEffort = ""
		return p.chat.Generate(ctx, sanitizedReq)
	}

	// Other operational error (401, 403, 429, 5xx, or network timeout) - fail fast immediately without latching
	return nil, err
}

// GenerateStream preserves the unary negotiation policy. A capability error
// can be retried through the existing negotiation path only before any text
// has been exposed to the caller.
func (p *AutoProvider) GenerateStream(ctx context.Context, req GenerateRequest, onTextDelta func(string) error) (*GenerateResponse, error) {
	return p.GenerateStreamWithCallbacks(ctx, req, StreamCallbacks{OnTextDelta: onTextDelta})
}

// GenerateStreamWithCallbacks preserves the unary negotiation policy while
// forwarding both text and reasoning deltas. Any visible text or reasoning delta
// prevents silent fallback retries.
func (p *AutoProvider) GenerateStreamWithCallbacks(ctx context.Context, req GenerateRequest, cb StreamCallbacks) (*GenerateResponse, error) {
	currentLatch := atomic.LoadInt32(&p.latch)
	if currentLatch == latchResponses {
		return p.responses.GenerateStreamWithCallbacks(ctx, req, cb)
	}
	mode := atomic.LoadInt32(&p.reasoningMode)
	switch mode {
	case reasoningModeNone:
		req.ReasoningEffort = "none"
	case reasoningModeOmit:
		req.ReasoningEffort = ""
	}
	wrapCallbacks := func(visible *bool) StreamCallbacks {
		return StreamCallbacks{
			OnTextDelta: func(delta string) error {
				if delta != "" {
					*visible = true
				}
				if cb.OnTextDelta != nil {
					return cb.OnTextDelta(delta)
				}
				return nil
			},
			OnReasoningDelta: func(delta string) error {
				if delta != "" {
					*visible = true
				}
				if cb.OnReasoningDelta != nil {
					return cb.OnReasoningDelta(delta)
				}
				return nil
			},
		}
	}
	if currentLatch == latchChat {
		visible := false
		resp, err := p.chat.GenerateStreamWithCallbacks(ctx, req, wrapCallbacks(&visible))
		if err == nil {
			return resp, nil
		}
		kind := ParseCapabilityError(err)
		if !visible && (kind == CapabilityErrorReasoningConflict || kind == CapabilityErrorParamRejected) {
			return p.Generate(ctx, req)
		}
		return nil, err
	}

	visible := false
	resp, err := p.chat.GenerateStreamWithCallbacks(ctx, req, wrapCallbacks(&visible))
	if err == nil {
		if len(req.Tools) > 0 {
			atomic.CompareAndSwapInt32(&p.latch, latchUnset, latchChat)
		}
		return resp, nil
	}
	if visible {
		return nil, err
	}
	kind := ParseCapabilityError(err)
	if kind == CapabilityErrorReasoningConflict || kind == CapabilityErrorParamRejected {
		return p.Generate(ctx, req)
	}
	return nil, err
}
