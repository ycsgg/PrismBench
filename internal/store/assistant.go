package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/prismbench/prismbench/internal/domain"
)

func (s *Store) CreateAssistantSession(ctx context.Context, sess *domain.AssistantSession) error {
	if sess == nil {
		return fmt.Errorf("assistant session is nil")
	}
	now := time.Now().UTC()
	if sess.ID == "" {
		sess.ID = "asst_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
	}
	if strings.TrimSpace(sess.Title) == "" {
		sess.Title = "New AI Analysis"
	}
	if sess.CreatedAt.IsZero() {
		sess.CreatedAt = now
	}
	if sess.UpdatedAt.IsZero() {
		sess.UpdatedAt = now
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO assistant_sessions (
	id, title, model_id, context_job_ids_json, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?)
`,
		sess.ID, sess.Title, sess.ModelID, mustJSON(sess.ContextJobIDs, "[]"),
		sess.CreatedAt.UTC().Format(time.RFC3339Nano),
		sess.UpdatedAt.UTC().Format(time.RFC3339Nano),
	)
	return err
}

func (s *Store) UpdateAssistantSession(ctx context.Context, sess *domain.AssistantSession) error {
	if sess == nil || sess.ID == "" {
		return fmt.Errorf("assistant session id is required")
	}
	sess.UpdatedAt = time.Now().UTC()
	_, err := s.db.ExecContext(ctx, `
UPDATE assistant_sessions
SET title = ?, model_id = ?, context_job_ids_json = ?, updated_at = ?
WHERE id = ?
`,
		sess.Title, sess.ModelID, mustJSON(sess.ContextJobIDs, "[]"),
		sess.UpdatedAt.UTC().Format(time.RFC3339Nano),
		sess.ID,
	)
	return err
}

func (s *Store) GetAssistantSession(ctx context.Context, id string) (*domain.AssistantSession, error) {
	row := s.db.QueryRowContext(ctx, `
SELECT id, title, model_id, context_job_ids_json, created_at, updated_at
FROM assistant_sessions WHERE id = ?
`, id)
	sess, err := scanAssistantSession(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return sess, err
}

func (s *Store) ListAssistantSessions(ctx context.Context) ([]domain.AssistantSession, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, title, model_id, context_job_ids_json, created_at, updated_at
FROM assistant_sessions
ORDER BY updated_at DESC, created_at DESC
`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []domain.AssistantSession{}
	for rows.Next() {
		sess, err := scanAssistantSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *sess)
	}
	return out, rows.Err()
}

func (s *Store) DeleteAssistantSession(ctx context.Context, id string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM assistant_sessions WHERE id = ?`, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Store) AppendAssistantMessage(ctx context.Context, msg *domain.AssistantMessage) error {
	if msg == nil || msg.SessionID == "" {
		return fmt.Errorf("assistant message session_id is required")
	}
	now := time.Now().UTC()
	if msg.ID == "" {
		msg.ID = "amsg_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	}
	if msg.CreatedAt.IsZero() {
		msg.CreatedAt = now
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if msg.Seq <= 0 {
		var maxSeq int
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) FROM assistant_messages WHERE session_id = ?`, msg.SessionID).Scan(&maxSeq); err != nil {
			return err
		}
		msg.Seq = maxSeq + 1
	}

	toolOK := 0
	if msg.ToolOK {
		toolOK = 1
	}

	_, err = tx.ExecContext(ctx, `
INSERT INTO assistant_messages (
	id, session_id, seq, role, content, reasoning,
	tool_calls_json, tool_call_id, tool_name, tool_ok, meta_json, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`,
		msg.ID, msg.SessionID, msg.Seq, msg.Role, msg.Content, msg.Reasoning,
		mustJSON(msg.ToolCalls, "[]"), msg.ToolCallID, msg.ToolName, toolOK,
		mustJSON(msg.Meta, "{}"), msg.CreatedAt.UTC().Format(time.RFC3339Nano),
	)
	if err != nil {
		return err
	}

	_, err = tx.ExecContext(ctx, `UPDATE assistant_sessions SET updated_at = ? WHERE id = ?`,
		now.Format(time.RFC3339Nano), msg.SessionID)
	if err != nil {
		return err
	}

	return tx.Commit()
}

func (s *Store) ListAssistantMessages(ctx context.Context, sessionID string) ([]domain.AssistantMessage, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, session_id, seq, role, content, reasoning,
	tool_calls_json, tool_call_id, tool_name, tool_ok, meta_json, created_at
FROM assistant_messages
WHERE session_id = ?
ORDER BY seq ASC, created_at ASC
`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []domain.AssistantMessage{}
	for rows.Next() {
		var m domain.AssistantMessage
		var tcJSON, metaJSON, createdAt string
		var toolOK int
		if err := rows.Scan(
			&m.ID, &m.SessionID, &m.Seq, &m.Role, &m.Content, &m.Reasoning,
			&tcJSON, &m.ToolCallID, &m.ToolName, &toolOK, &metaJSON, &createdAt,
		); err != nil {
			return nil, err
		}
		m.ToolOK = toolOK != 0
		_ = json.Unmarshal([]byte(tcJSON), &m.ToolCalls)
		if len(m.ToolCalls) == 0 {
			m.ToolCalls = nil
		}
		_ = json.Unmarshal([]byte(metaJSON), &m.Meta)
		if len(m.Meta) == 0 {
			m.Meta = nil
		}
		if t, err := time.Parse(time.RFC3339Nano, createdAt); err == nil {
			m.CreatedAt = t
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func scanAssistantSession(r rowScanner) (*domain.AssistantSession, error) {
	var s domain.AssistantSession
	var jobIDsJSON, createdAt, updatedAt string
	if err := r.Scan(&s.ID, &s.Title, &s.ModelID, &jobIDsJSON, &createdAt, &updatedAt); err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(jobIDsJSON), &s.ContextJobIDs)
	if s.ContextJobIDs == nil {
		s.ContextJobIDs = []string{}
	}
	if t, err := time.Parse(time.RFC3339Nano, createdAt); err == nil {
		s.CreatedAt = t
	}
	if t, err := time.Parse(time.RFC3339Nano, updatedAt); err == nil {
		s.UpdatedAt = t
	}
	return &s, nil
}
