// Package gateway implements a Hermes-style messaging gateway with persistent
// sender pairing approval and pure-Go webhook/HTTP adapters for Telegram,
// Discord, and Slack.
package gateway

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultPairingTTL is the default lifetime for issued 6-digit pairing codes.
	DefaultPairingTTL = 10 * time.Minute

	pairingCodeModulo = 1_000_000
)

var (
	// ErrInvalidOrExpiredCode is returned when approving a code that does not exist or has expired.
	ErrInvalidOrExpiredCode = errors.New("gateway: invalid or expired pairing code")
	// ErrAlreadyApproved is returned when issuing a pairing code for an already-approved sender.
	ErrAlreadyApproved = errors.New("gateway: sender is already approved")
)

// ApprovedSender records a (platform, senderID) pair authorized to interact with Buddy.
type ApprovedSender struct {
	Platform   string    `json:"platform"`
	SenderID   string    `json:"sender_id"`
	ApprovedAt time.Time `json:"approved_at"`
}

// PendingPairing records an outstanding timed 6-digit pairing challenge.
type PendingPairing struct {
	Code      string    `json:"code"`
	Platform  string    `json:"platform"`
	SenderID  string    `json:"sender_id"`
	ExpiresAt time.Time `json:"expires_at"`
}

type pairingState struct {
	Approved []ApprovedSender `json:"approved"`
	Pending  []PendingPairing `json:"pending"`
}

// PairingStore persists approved senders and pending pairing codes in an atomic
// 0600 JSON file (typically ~/.buddy/gateway-pairing.json).
type PairingStore struct {
	mu    sync.Mutex
	path  string
	ttl   time.Duration
	now   func() time.Time
	state pairingState
}

// DefaultPairingStorePath returns ~/.buddy/gateway-pairing.json for the given home directory.
func DefaultPairingStorePath(userHome string) string {
	return filepath.Join(userHome, ".buddy", "gateway-pairing.json")
}

// PairingOption configures a PairingStore.
type PairingOption func(*PairingStore)

// WithPairingTTL overrides the default 10-minute pairing code TTL.
func WithPairingTTL(ttl time.Duration) PairingOption {
	return func(s *PairingStore) {
		if ttl > 0 {
			s.ttl = ttl
		}
	}
}

// WithPairingClock overrides the clock used for TTL checks (intended for tests).
func WithPairingClock(now func() time.Time) PairingOption {
	return func(s *PairingStore) {
		if now != nil {
			s.now = now
		}
	}
}

// NewPairingStore opens or initializes a PairingStore at path.
func NewPairingStore(path string, opts ...PairingOption) (*PairingStore, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("gateway: pairing store path must not be empty")
	}
	s := &PairingStore{
		path: path,
		ttl:  DefaultPairingTTL,
		now:  time.Now,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	if err := s.loadLocked(); err != nil {
		return nil, err
	}
	return s, nil
}

// IsApproved reports whether the (platform, senderID) pair is currently approved.
func (s *PairingStore) IsApproved(platform, senderID string) bool {
	p, id := normalizePair(platform, senderID)
	if p == "" || id == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, entry := range s.state.Approved {
		if entry.Platform == p && entry.SenderID == id {
			return true
		}
	}
	return false
}

// IssueCode returns a valid 6-digit pairing code for an unknown (platform, senderID).
// If an unexpired code already exists for the pair, it is returned without creating a duplicate.
func (s *PairingStore) IssueCode(platform, senderID string) (string, error) {
	p, id := normalizePair(platform, senderID)
	if p == "" || id == "" {
		return "", errors.New("gateway: platform and sender_id are required")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now().UTC()
	pruned := s.pruneExpiredLocked(now)

	for _, entry := range s.state.Approved {
		if entry.Platform == p && entry.SenderID == id {
			if pruned {
				_ = s.saveLocked()
			}
			return "", ErrAlreadyApproved
		}
	}

	for _, pending := range s.state.Pending {
		if pending.Platform == p && pending.SenderID == id && pending.ExpiresAt.After(now) {
			if pruned {
				if err := s.saveLocked(); err != nil {
					return "", err
				}
			}
			return pending.Code, nil
		}
	}

	code, err := s.generateUniqueCodeLocked()
	if err != nil {
		return "", err
	}
	s.state.Pending = append(s.state.Pending, PendingPairing{
		Code:      code,
		Platform:  p,
		SenderID:  id,
		ExpiresAt: now.Add(s.ttl),
	})
	if err := s.saveLocked(); err != nil {
		return "", err
	}
	return code, nil
}

// ApproveCode approves the pending pairing challenge matching code (constant-time comparison).
func (s *PairingStore) ApproveCode(code string) (ApprovedSender, error) {
	trimmed := strings.TrimSpace(code)
	if trimmed == "" {
		return ApprovedSender{}, ErrInvalidOrExpiredCode
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now().UTC()
	pruned := s.pruneExpiredLocked(now)

	matchIdx := -1
	for i, pending := range s.state.Pending {
		if len(pending.Code) == len(trimmed) &&
			subtle.ConstantTimeCompare([]byte(pending.Code), []byte(trimmed)) == 1 {
			matchIdx = i
		}
	}
	if matchIdx < 0 {
		if pruned {
			_ = s.saveLocked()
		}
		return ApprovedSender{}, ErrInvalidOrExpiredCode
	}

	matched := s.state.Pending[matchIdx]
	s.state.Pending = append(s.state.Pending[:matchIdx], s.state.Pending[matchIdx+1:]...)

	// Replace any existing entry for the same sender.
	approved := ApprovedSender{
		Platform:   matched.Platform,
		SenderID:   matched.SenderID,
		ApprovedAt: now,
	}
	updated := false
	for i, entry := range s.state.Approved {
		if entry.Platform == matched.Platform && entry.SenderID == matched.SenderID {
			s.state.Approved[i] = approved
			updated = true
			break
		}
	}
	if !updated {
		s.state.Approved = append(s.state.Approved, approved)
	}

	if err := s.saveLocked(); err != nil {
		return ApprovedSender{}, err
	}
	return approved, nil
}

// Revoke removes approval (and any pending codes) for the (platform, senderID) pair.
func (s *PairingStore) Revoke(platform, senderID string) error {
	p, id := normalizePair(platform, senderID)
	if p == "" || id == "" {
		return errors.New("gateway: platform and sender_id are required")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	changed := false
	filteredApproved := make([]ApprovedSender, 0, len(s.state.Approved))
	for _, entry := range s.state.Approved {
		if entry.Platform == p && entry.SenderID == id {
			changed = true
			continue
		}
		filteredApproved = append(filteredApproved, entry)
	}
	s.state.Approved = filteredApproved

	filteredPending := make([]PendingPairing, 0, len(s.state.Pending))
	for _, entry := range s.state.Pending {
		if entry.Platform == p && entry.SenderID == id {
			changed = true
			continue
		}
		filteredPending = append(filteredPending, entry)
	}
	s.state.Pending = filteredPending

	if !changed {
		return nil
	}
	return s.saveLocked()
}

// ListApproved returns a snapshot of all approved senders.
func (s *PairingStore) ListApproved() []ApprovedSender {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]ApprovedSender, len(s.state.Approved))
	copy(out, s.state.Approved)
	return out
}

// ListPending returns a snapshot of all unexpired pending pairing codes.
func (s *PairingStore) ListPending() []PendingPairing {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now().UTC()
	out := make([]PendingPairing, 0, len(s.state.Pending))
	for _, p := range s.state.Pending {
		if p.ExpiresAt.After(now) {
			out = append(out, p)
		}
	}
	return out
}

func (s *PairingStore) pruneExpiredLocked(now time.Time) bool {
	if len(s.state.Pending) == 0 {
		return false
	}
	kept := make([]PendingPairing, 0, len(s.state.Pending))
	pruned := false
	for _, pending := range s.state.Pending {
		if pending.ExpiresAt.After(now) {
			kept = append(kept, pending)
		} else {
			pruned = true
		}
	}
	s.state.Pending = kept
	return pruned
}

func (s *PairingStore) generateUniqueCodeLocked() (string, error) {
	existing := make(map[string]struct{}, len(s.state.Pending))
	for _, p := range s.state.Pending {
		existing[p.Code] = struct{}{}
	}
	maxVal := big.NewInt(pairingCodeModulo)
	for range 32 {
		n, err := rand.Int(rand.Reader, maxVal)
		if err != nil {
			return "", fmt.Errorf("gateway: generate pairing code: %w", err)
		}
		code := fmt.Sprintf("%06d", n.Int64())
		if _, dup := existing[code]; !dup {
			return code, nil
		}
	}
	return "", errors.New("gateway: exhausted pairing code generation attempts")
}

func (s *PairingStore) loadLocked() error {
	data, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			s.state = pairingState{
				Approved: []ApprovedSender{},
				Pending:  []PendingPairing{},
			}
			return nil
		}
		return fmt.Errorf("gateway: read pairing store (%s): %w", s.path, err)
	}
	if len(data) == 0 {
		s.state = pairingState{
			Approved: []ApprovedSender{},
			Pending:  []PendingPairing{},
		}
		return nil
	}
	var st pairingState
	if err := json.Unmarshal(data, &st); err != nil {
		return fmt.Errorf("gateway: decode pairing store (%s): %w", s.path, err)
	}
	if st.Approved == nil {
		st.Approved = []ApprovedSender{}
	}
	if st.Pending == nil {
		st.Pending = []PendingPairing{}
	}
	s.state = st
	return nil
}

func (s *PairingStore) saveLocked() error {
	if s.state.Approved == nil {
		s.state.Approved = []ApprovedSender{}
	}
	if s.state.Pending == nil {
		s.state.Pending = []PendingPairing{}
	}
	data, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return fmt.Errorf("gateway: encode pairing store: %w", err)
	}
	data = append(data, '\n')

	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("gateway: create pairing store dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".gateway-pairing-*")
	if err != nil {
		return fmt.Errorf("gateway: create temp pairing file: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, s.path)
}

func normalizePair(platform, senderID string) (string, string) {
	return strings.ToLower(strings.TrimSpace(platform)), strings.TrimSpace(senderID)
}
