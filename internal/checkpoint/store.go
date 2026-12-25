package checkpoint

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// MaxCheckpoints is the bounded ring capacity per conversation.
const MaxCheckpoints = 100

// Checkpoint records metadata for a captured workspace tree snapshot.
type Checkpoint struct {
	ID             string    `json:"id"`
	ConversationID string    `json:"conversation_id"`
	TurnID         string    `json:"turn_id"`
	Step           int       `json:"step"`
	PromptPreview  string    `json:"prompt_preview"`
	TreeHash       string    `json:"tree_hash"`
	CreatedAt      time.Time `json:"created_at"`
}

type checkpointStoreFile struct {
	Version       int                     `json:"version"`
	Conversations map[string][]Checkpoint `json:"conversations"`
}

func (m *Manager) metadataFilePath() string {
	return filepath.Join(m.stateDir, "checkpoints.json")
}

func (m *Manager) ensureMetadataLoadedLocked() error {
	if m.metaLoaded {
		return nil
	}
	if m.checkpoints == nil {
		m.checkpoints = make(map[string][]Checkpoint)
	}
	data, err := os.ReadFile(m.metadataFilePath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			m.metaLoaded = true
			return nil
		}
		return fmt.Errorf("checkpoint: read metadata: %w", err)
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		m.metaLoaded = true
		return nil
	}
	var store checkpointStoreFile
	if err := json.Unmarshal(data, &store); err != nil {
		return fmt.Errorf("checkpoint: decode metadata: %w", err)
	}
	if store.Conversations != nil {
		m.checkpoints = store.Conversations
	}
	m.metaLoaded = true
	return nil
}

func (m *Manager) persistMetadataLocked() error {
	store := checkpointStoreFile{
		Version:       1,
		Conversations: m.checkpoints,
	}
	data, err := json.MarshalIndent(store, "", "  ")
	if err != nil {
		return fmt.Errorf("checkpoint: encode metadata: %w", err)
	}
	data = append(data, '\n')
	return atomicWriteFile(m.metadataFilePath(), data, 0o600)
}

// SaveCheckpoint appends (or updates by ID) a checkpoint in the bounded
// in-memory/JSON ring for cp.ConversationID, retaining at most MaxCheckpoints
// most recent entries per conversation.
func (m *Manager) SaveCheckpoint(cp Checkpoint) error {
	if m == nil || m.stateDir == "" {
		return errors.New("checkpoint: stateDir is required")
	}
	if err := validateTreeHash(cp.TreeHash); err != nil {
		return fmt.Errorf("checkpoint: invalid TreeHash: %w", err)
	}
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = time.Now().UTC()
	}

	m.metaMu.Lock()
	defer m.metaMu.Unlock()

	if strings.TrimSpace(cp.ID) == "" {
		m.nextID++
		cp.ID = fmt.Sprintf("cp-%d-%d-%s", cp.CreatedAt.UnixNano(), m.nextID, cp.TreeHash[:8])
	}

	if err := m.ensureMetadataLoadedLocked(); err != nil {
		return err
	}

	ring := m.checkpoints[cp.ConversationID]
	replaced := false
	for i := range ring {
		if ring[i].ID == cp.ID {
			ring[i] = cp
			replaced = true
			break
		}
	}
	if !replaced {
		ring = append(ring, cp)
	}
	if len(ring) > MaxCheckpoints {
		ring = append([]Checkpoint(nil), ring[len(ring)-MaxCheckpoints:]...)
	}
	m.checkpoints[cp.ConversationID] = ring

	return m.persistMetadataLocked()
}

// ListCheckpoints returns a copy of checkpoints for conversationID (oldest to
// newest). If conversationID is empty, checkpoints across all conversations are
// returned sorted by CreatedAt ascending.
func (m *Manager) ListCheckpoints(conversationID string) ([]Checkpoint, error) {
	if m == nil || m.stateDir == "" {
		return nil, errors.New("checkpoint: stateDir is required")
	}

	m.metaMu.Lock()
	defer m.metaMu.Unlock()

	if err := m.ensureMetadataLoadedLocked(); err != nil {
		return nil, err
	}

	if conversationID != "" {
		ring := m.checkpoints[conversationID]
		if len(ring) == 0 {
			return nil, nil
		}
		out := make([]Checkpoint, len(ring))
		copy(out, ring)
		return out, nil
	}

	var all []Checkpoint
	for _, ring := range m.checkpoints {
		all = append(all, ring...)
	}
	sort.SliceStable(all, func(i, j int) bool {
		return all[i].CreatedAt.Before(all[j].CreatedAt)
	})
	return all, nil
}

// GetCheckpoint looks up a single checkpoint by conversationID and id.
func (m *Manager) GetCheckpoint(conversationID, id string) (Checkpoint, bool, error) {
	if m == nil || m.stateDir == "" {
		return Checkpoint{}, false, errors.New("checkpoint: stateDir is required")
	}

	m.metaMu.Lock()
	defer m.metaMu.Unlock()

	if err := m.ensureMetadataLoadedLocked(); err != nil {
		return Checkpoint{}, false, err
	}

	for _, cp := range m.checkpoints[conversationID] {
		if cp.ID == id {
			return cp, true, nil
		}
	}
	return Checkpoint{}, false, nil
}

// PruneCheckpoints trims stored checkpoints to at most keep most recent entries
// for conversationID (or across every conversation when conversationID is
// empty), returning the number of removed checkpoints.
func (m *Manager) PruneCheckpoints(conversationID string, keep int) (int, error) {
	if m == nil || m.stateDir == "" {
		return 0, errors.New("checkpoint: stateDir is required")
	}
	if keep < 0 {
		keep = 0
	}
	if keep > MaxCheckpoints {
		keep = MaxCheckpoints
	}

	m.metaMu.Lock()
	defer m.metaMu.Unlock()

	if err := m.ensureMetadataLoadedLocked(); err != nil {
		return 0, err
	}

	pruned := 0
	pruneKey := func(convID string) {
		ring := m.checkpoints[convID]
		if len(ring) <= keep {
			return
		}
		pruned += len(ring) - keep
		if keep == 0 {
			delete(m.checkpoints, convID)
			return
		}
		m.checkpoints[convID] = append([]Checkpoint(nil), ring[len(ring)-keep:]...)
	}

	if conversationID != "" {
		pruneKey(conversationID)
	} else {
		keys := make([]string, 0, len(m.checkpoints))
		for k := range m.checkpoints {
			keys = append(keys, k)
		}
		for _, k := range keys {
			pruneKey(k)
		}
	}

	if pruned > 0 {
		if err := m.persistMetadataLocked(); err != nil {
			return 0, err
		}
	}
	return pruned, nil
}

// DeleteCheckpoints removes all checkpoint metadata recorded for conversationID.
func (m *Manager) DeleteCheckpoints(conversationID string) error {
	if m == nil || m.stateDir == "" {
		return errors.New("checkpoint: stateDir is required")
	}
	if strings.TrimSpace(conversationID) == "" {
		return nil
	}

	m.metaMu.Lock()
	defer m.metaMu.Unlock()

	if err := m.ensureMetadataLoadedLocked(); err != nil {
		return err
	}
	if _, ok := m.checkpoints[conversationID]; !ok {
		return nil
	}
	delete(m.checkpoints, conversationID)
	return m.persistMetadataLocked()
}
