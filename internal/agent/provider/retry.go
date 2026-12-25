package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/openai/openai-go"
)

const (
	// DefaultMaxRetries is the default number of retry attempts for transient LLM errors.
	DefaultMaxRetries = 3
	// DefaultRetryBaseDelay is the initial backoff delay before jitter.
	DefaultRetryBaseDelay = 500 * time.Millisecond
	// DefaultRetryMaxDelay caps exponential backoff and Retry-After delays.
	DefaultRetryMaxDelay = 30 * time.Second
)

// HTTPStatusError represents an HTTP error response from a native LLM provider,
// carrying status code and optional Retry-After duration for transient retry logic.
type HTTPStatusError struct {
	Provider   string
	StatusCode int
	Message    string
	Body       string
	RetryAfter time.Duration
}

func (e *HTTPStatusError) Error() string {
	prefix := "provider"
	if e.Provider != "" {
		prefix = e.Provider
	}
	if e.Message != "" {
		return fmt.Sprintf("%s HTTP %d: %s", prefix, e.StatusCode, e.Message)
	}
	if e.Body != "" {
		return fmt.Sprintf("%s HTTP %d: %s", prefix, e.StatusCode, e.Body)
	}
	return fmt.Sprintf("%s HTTP %d", prefix, e.StatusCode)
}

// RetryPolicy configures bounded exponential backoff with jitter for transient LLM failures.
type RetryPolicy struct {
	MaxRetries int
	BaseDelay  time.Duration
	MaxDelay   time.Duration
	// Sleep overrides time-based waiting in tests. If nil, a context-aware timer is used.
	Sleep func(ctx context.Context, d time.Duration) error
	// RandFloat64 overrides jitter randomness in tests (expected in [0.0, 1.0)).
	RandFloat64 func() float64
}

// DefaultRetryPolicy returns the standard retry policy (3 retries, 500ms base, 30s cap).
func DefaultRetryPolicy() RetryPolicy {
	return RetryPolicy{
		MaxRetries: DefaultMaxRetries,
		BaseDelay:  DefaultRetryBaseDelay,
		MaxDelay:   DefaultRetryMaxDelay,
	}
}

func (p RetryPolicy) normalized() RetryPolicy {
	if p.MaxRetries < 0 {
		p.MaxRetries = 0
	}
	if p.BaseDelay <= 0 {
		p.BaseDelay = DefaultRetryBaseDelay
	}
	if p.MaxDelay <= 0 {
		p.MaxDelay = DefaultRetryMaxDelay
	}
	if p.MaxDelay < p.BaseDelay {
		p.MaxDelay = p.BaseDelay
	}
	if p.Sleep == nil {
		p.Sleep = sleepWithContext
	}
	if p.RandFloat64 == nil {
		p.RandFloat64 = rand.Float64
	}
	return p
}

// BackoffDelay computes the jittered exponential backoff delay for attempt (0-indexed),
// respecting retryAfter when present while capping at MaxDelay.
func (p RetryPolicy) BackoffDelay(attempt int, retryAfter time.Duration) time.Duration {
	norm := p.normalized()
	if attempt < 0 {
		attempt = 0
	}

	exp := float64(norm.BaseDelay) * math.Pow(2, float64(attempt))
	capped := time.Duration(math.Min(exp, float64(norm.MaxDelay)))
	// Equal jitter in [0.5*capped, capped] prevents thundering herds while keeping progress predictable.
	jitter := 0.5 + 0.5*norm.RandFloat64()
	delay := time.Duration(float64(capped) * jitter)

	if retryAfter > 0 {
		if retryAfter > norm.MaxDelay {
			retryAfter = norm.MaxDelay
		}
		if retryAfter > delay {
			return retryAfter
		}
	}
	return delay
}

// Do executes fn with transient-error retries according to the policy.
// If canRetry is non-nil and returns false, Do stops immediately without retrying.
func (p RetryPolicy) Do(ctx context.Context, canRetry func() bool, fn func() error) error {
	norm := p.normalized()
	var lastErr error
	for attempt := 0; attempt <= norm.MaxRetries; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := fn()
		if err == nil {
			return nil
		}
		lastErr = err
		if attempt == norm.MaxRetries {
			return lastErr
		}
		if canRetry != nil && !canRetry() {
			return lastErr
		}
		retryable, retryAfter := ClassifyTransientError(err)
		if !retryable {
			return lastErr
		}
		delay := norm.BackoffDelay(attempt, retryAfter)
		if sleepErr := norm.Sleep(ctx, delay); sleepErr != nil {
			return sleepErr
		}
	}
	return lastErr
}

// ClassifyTransientError determines whether an LLM error is transient (HTTP 429,
// 500/502/503/504/529, or transient network/EOF failures) and extracts any Retry-After delay.
// It explicitly fails fast on context cancellation/deadlines and client 4xx errors (400/401/403/404/405/422).
func ClassifyTransientError(err error) (retryable bool, retryAfter time.Duration) {
	if err == nil {
		return false, 0
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false, 0
	}

	var statusErr *HTTPStatusError
	if errors.As(err, &statusErr) {
		return isRetryableStatus(statusErr.StatusCode), statusErr.RetryAfter
	}

	var apiErr *openai.Error
	if errors.As(err, &apiErr) {
		if !isRetryableStatus(apiErr.StatusCode) {
			return false, 0
		}
		var ra time.Duration
		if apiErr.Response != nil {
			ra = ParseRetryAfter(apiErr.Response.Header.Get("Retry-After"))
		}
		return true, ra
	}

	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true, 0
	}

	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		if errors.Is(urlErr.Err, context.Canceled) || errors.Is(urlErr.Err, context.DeadlineExceeded) {
			return false, 0
		}
		return true, 0
	}

	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return true, 0
	}

	var netErr net.Error
	if errors.As(err, &netErr) {
		return true, 0
	}

	msg := strings.ToLower(err.Error())
	for _, marker := range []string{
		"connection reset by peer",
		"broken pipe",
		"unexpected eof",
		"tls handshake timeout",
		"server closed idle connection",
		"http2: client connection lost",
		"connection refused",
	} {
		if strings.Contains(msg, marker) {
			return true, 0
		}
	}

	return false, 0
}

func isRetryableStatus(code int) bool {
	switch code {
	case http.StatusTooManyRequests,
		http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout,
		529: // Anthropic overloaded_error
		return true
	default:
		return false
	}
}

// ParseRetryAfter parses an HTTP Retry-After header value (delta-seconds or HTTP-date).
func ParseRetryAfter(val string) time.Duration {
	val = strings.TrimSpace(val)
	if val == "" {
		return 0
	}
	if secs, err := strconv.ParseFloat(val, 64); err == nil {
		if secs <= 0 {
			return 0
		}
		return time.Duration(secs * float64(time.Second))
	}
	if t, err := http.ParseTime(val); err == nil {
		d := time.Until(t)
		if d > 0 {
			return d
		}
	}
	return 0
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// RetryProvider wraps a ModelProvider with automatic transient-error retries.
type RetryProvider struct {
	inner  ModelProvider
	policy RetryPolicy
}

// NewRetryProvider wraps inner with transient-error retries. If inner is already
// a *RetryProvider, its inner provider is wrapped once with the new policy.
func NewRetryProvider(inner ModelProvider, policy RetryPolicy) *RetryProvider {
	if rp, ok := inner.(*RetryProvider); ok {
		inner = rp.inner
	}
	return &RetryProvider{
		inner:  inner,
		policy: policy,
	}
}

// Protocol delegates to the underlying provider.
func (p *RetryProvider) Protocol() string {
	return p.inner.Protocol()
}

// Generate retries transient failures on the underlying provider.
func (p *RetryProvider) Generate(ctx context.Context, req GenerateRequest) (*GenerateResponse, error) {
	var resp *GenerateResponse
	err := p.policy.Do(ctx, nil, func() error {
		r, err := p.inner.Generate(ctx, req)
		if err != nil {
			return err
		}
		resp = r
		return nil
	})
	if err != nil {
		return nil, err
	}
	return resp, nil
}

// GenerateStream retries transient failures on the underlying provider only if
// no visible text delta has been emitted to the caller yet.
func (p *RetryProvider) GenerateStream(ctx context.Context, req GenerateRequest, onTextDelta func(string) error) (*GenerateResponse, error) {
	return p.GenerateStreamWithCallbacks(ctx, req, StreamCallbacks{OnTextDelta: onTextDelta})
}

// GenerateStreamWithCallbacks retries transient failures on the underlying provider
// only if neither visible text nor reasoning deltas have been emitted yet.
func (p *RetryProvider) GenerateStreamWithCallbacks(ctx context.Context, req GenerateRequest, cb StreamCallbacks) (*GenerateResponse, error) {
	if reasoningProv, ok := p.inner.(ReasoningStreamProvider); ok {
		var resp *GenerateResponse
		visible := false
		err := p.policy.Do(ctx, func() bool { return !visible }, func() error {
			wrapped := StreamCallbacks{
				OnTextDelta: func(delta string) error {
					if delta != "" {
						visible = true
					}
					if cb.OnTextDelta != nil {
						return cb.OnTextDelta(delta)
					}
					return nil
				},
				OnReasoningDelta: func(delta string) error {
					if delta != "" {
						visible = true
					}
					if cb.OnReasoningDelta != nil {
						return cb.OnReasoningDelta(delta)
					}
					return nil
				},
				OnToolArgDelta: func(toolID, toolName, argDelta string) {
					if argDelta != "" {
						visible = true
					}
					if cb.OnToolArgDelta != nil {
						cb.OnToolArgDelta(toolID, toolName, argDelta)
					}
				},
			}
			r, err := reasoningProv.GenerateStreamWithCallbacks(ctx, req, wrapped)
			if err != nil {
				return err
			}
			resp = r
			return nil
		})
		if err != nil {
			return nil, err
		}
		return resp, nil
	}

	streamProv, ok := p.inner.(StreamModelProvider)
	if !ok {
		return p.Generate(ctx, req)
	}
	var resp *GenerateResponse
	visible := false
	err := p.policy.Do(ctx, func() bool { return !visible }, func() error {
		wrappedDelta := func(delta string) error {
			if delta != "" {
				visible = true
			}
			if cb.OnTextDelta != nil {
				return cb.OnTextDelta(delta)
			}
			return nil
		}
		r, err := streamProv.GenerateStream(ctx, req, wrappedDelta)
		if err != nil {
			return err
		}
		resp = r
		return nil
	})
	if err != nil {
		return nil, err
	}
	return resp, nil
}
