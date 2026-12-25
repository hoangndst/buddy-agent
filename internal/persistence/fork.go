package persistence

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ForkConversation atomically clones a conversation session, its provider profile (if any),
// all turns (indexed into turns_fts via the AFTER INSERT trigger), and its latest episodic snapshot
// under newConversationID without mutating the source conversation.
func (s *SQLiteStore) ForkConversation(ctx context.Context, sourceConversationID, newConversationID string) (*SessionRecord, error) {
	if sourceConversationID == "" {
		return nil, errors.New("source conversation ID is required")
	}
	if newConversationID == "" {
		return nil, errors.New("new conversation ID is required")
	}
	if sourceConversationID == newConversationID {
		return nil, errors.New("new conversation ID must differ from source conversation ID")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.writerDB.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin fork conversation transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var (
		task            string
		model           string
		workingDir      string
		maxSteps        int
		totalSteps      int
		promptTokens    int64
		compTokens      int64
		reasonTokens    int64
		totalTokens     int64
		parentSessionID sql.NullString
		role            string
		depth           int
		interactionKind string
		historyRevision int64
	)

	err = tx.QueryRowContext(ctx, `
		SELECT task, model, working_dir, max_steps, total_steps,
		       prompt_tokens, completion_tokens, reasoning_tokens, total_tokens,
		       parent_session_id, role, depth, interaction_kind, history_revision
		FROM sessions
		WHERE id = ?
	`, sourceConversationID).Scan(
		&task,
		&model,
		&workingDir,
		&maxSteps,
		&totalSteps,
		&promptTokens,
		&compTokens,
		&reasonTokens,
		&totalTokens,
		&parentSessionID,
		&role,
		&depth,
		&interactionKind,
		&historyRevision,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSessionNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load source conversation %q: %w", sourceConversationID, err)
	}

	now := time.Now().UTC()
	const forkedStatus = SessionStatus("idle")

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO sessions (
			id, created_at, updated_at, status, task, model, working_dir,
			max_steps, total_steps, prompt_tokens, completion_tokens,
			reasoning_tokens, total_tokens, error_message,
			parent_session_id, role, depth, interaction_kind, history_revision
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, ?, ?, ?, ?, ?)
	`,
		newConversationID, now, now, string(forkedStatus), task, model, workingDir,
		maxSteps, totalSteps, promptTokens, compTokens,
		reasonTokens, totalTokens,
		parentSessionID, role, depth, interactionKind, historyRevision,
	); err != nil {
		return nil, fmt.Errorf("insert forked session %q: %w", newConversationID, err)
	}

	// Preserve provider_profile when present on the source conversation.
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO conversation_provider_profiles (
			conversation_id, base_url, api_type, model, reasoning_effort,
			max_steps, max_context_tokens, max_output_chars, working_tail_size,
			requires_mcp_config, requires_env, credential_source,
			policy_sandbox, policy_approval, policy_network
		)
		SELECT ?, base_url, api_type, model, reasoning_effort,
		       max_steps, max_context_tokens, max_output_chars, working_tail_size,
		       requires_mcp_config, requires_env, credential_source,
		       policy_sandbox, policy_approval, policy_network
		FROM conversation_provider_profiles
		WHERE conversation_id = ?
	`, newConversationID, sourceConversationID); err != nil {
		return nil, fmt.Errorf("copy provider profile to %q: %w", newConversationID, err)
	}

	// Copy all turns; trg_turns_fts_insert populates turns_fts automatically
	// using the forked session row's interaction_kind.
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO turns (
			session_id, step_number, role, content, reasoning_content, tool_calls,
			prompt_tokens, completion_tokens, reasoning_tokens, total_tokens,
			duration_ms, created_at, conversation_turn_id, history_revision
		)
		SELECT ?, step_number, role, content, reasoning_content, tool_calls,
		       prompt_tokens, completion_tokens, reasoning_tokens, total_tokens,
		       duration_ms, created_at, conversation_turn_id, history_revision
		FROM turns
		WHERE session_id = ?
		ORDER BY step_number ASC
	`, newConversationID, sourceConversationID); err != nil {
		return nil, fmt.Errorf("copy turns to %q: %w", newConversationID, err)
	}

	// Copy latest episodic snapshot if present.
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO episodic_snapshots (
			session_id, step_number, distilled_narrative, state_tracker,
			current_tokens, created_at, history_revision
		)
		SELECT ?, step_number, distilled_narrative, state_tracker,
		       current_tokens, created_at, history_revision
		FROM episodic_snapshots
		WHERE session_id = ?
		ORDER BY step_number DESC, id DESC
		LIMIT 1
	`, newConversationID, sourceConversationID); err != nil {
		return nil, fmt.Errorf("copy latest episodic snapshot to %q: %w", newConversationID, err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit fork conversation transaction: %w", err)
	}

	rec := &SessionRecord{
		ID:        newConversationID,
		CreatedAt: now,
		UpdatedAt: now,
		Status:    forkedStatus,
		Task:      task,
		Model:     model,
		WorkingDir: workingDir,
		MaxSteps:  maxSteps,
		TotalSteps: totalSteps,
		TokenUsage: TokenUsage{
			PromptTokens:     promptTokens,
			CompletionTokens: compTokens,
			ReasoningTokens:  reasonTokens,
			TotalTokens:      totalTokens,
		},
		Role:            role,
		Depth:           depth,
		InteractionKind: InteractionKind(interactionKind),
	}
	if parentSessionID.Valid {
		p := parentSessionID.String
		rec.ParentSessionID = &p
	}
	return rec, nil
}
