package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
)

func normalizeGroupTaskIDs(in []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, raw := range in {
		id := strings.TrimSpace(raw)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

func (s *Store) ListBenchmarkGroups(ctx context.Context) ([]domain.BenchmarkGroup, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, description, task_ids_json, created_at, updated_at
		FROM benchmark_groups
		ORDER BY updated_at DESC, name ASC`)
	if err != nil {
		return nil, fmt.Errorf("list benchmark groups: %w", err)
	}
	defer rows.Close()

	out := make([]domain.BenchmarkGroup, 0)
	for rows.Next() {
		g, err := scanBenchmarkGroup(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *g)
	}
	return out, rows.Err()
}

func (s *Store) GetBenchmarkGroup(ctx context.Context, id string) (*domain.BenchmarkGroup, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, name, description, task_ids_json, created_at, updated_at
		FROM benchmark_groups
		WHERE id = ?`, id)
	g, err := scanBenchmarkGroup(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get benchmark group %q: %w", id, err)
	}
	return g, nil
}

func (s *Store) UpsertBenchmarkGroup(ctx context.Context, g *domain.BenchmarkGroup) error {
	if g == nil {
		return fmt.Errorf("benchmark group is nil")
	}
	g.ID = strings.TrimSpace(g.ID)
	g.Name = strings.TrimSpace(g.Name)
	g.Description = strings.TrimSpace(g.Description)
	if g.ID == "" {
		return fmt.Errorf("benchmark group id is required")
	}
	if g.Name == "" {
		return fmt.Errorf("benchmark group name is required")
	}
	g.TaskIDs = normalizeGroupTaskIDs(g.TaskIDs)

	now := time.Now().UTC()
	if g.CreatedAt.IsZero() {
		g.CreatedAt = now
	}
	if g.UpdatedAt.IsZero() {
		g.UpdatedAt = now
	}

	taskIDsJSON, err := json.Marshal(g.TaskIDs)
	if err != nil {
		return fmt.Errorf("marshal task_ids: %w", err)
	}

	_, err = s.db.ExecContext(ctx, `
		INSERT INTO benchmark_groups (id, name, description, task_ids_json, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name = excluded.name,
			description = excluded.description,
			task_ids_json = excluded.task_ids_json,
			updated_at = excluded.updated_at`,
		g.ID,
		g.Name,
		g.Description,
		string(taskIDsJSON),
		g.CreatedAt.UTC().Format(time.RFC3339Nano),
		g.UpdatedAt.UTC().Format(time.RFC3339Nano),
	)
	if err != nil {
		return fmt.Errorf("upsert benchmark group %q: %w", g.ID, err)
	}
	return nil
}

func (s *Store) DeleteBenchmarkGroup(ctx context.Context, id string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM benchmark_groups WHERE id = ?`, id)
	if err != nil {
		return false, fmt.Errorf("delete benchmark group %q: %w", id, err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

type benchmarkGroupScanner interface {
	Scan(dest ...any) error
}

func scanBenchmarkGroup(sc benchmarkGroupScanner) (*domain.BenchmarkGroup, error) {
	var (
		g           domain.BenchmarkGroup
		taskIDsJSON string
		createdRaw  string
		updatedRaw  string
	)
	if err := sc.Scan(&g.ID, &g.Name, &g.Description, &taskIDsJSON, &createdRaw, &updatedRaw); err != nil {
		return nil, err
	}
	var taskIDs []string
	if taskIDsJSON != "" {
		_ = json.Unmarshal([]byte(taskIDsJSON), &taskIDs)
	}
	g.TaskIDs = normalizeGroupTaskIDs(taskIDs)
	if t, err := time.Parse(time.RFC3339Nano, createdRaw); err == nil {
		g.CreatedAt = t
	} else if t, err := time.Parse(time.RFC3339, createdRaw); err == nil {
		g.CreatedAt = t
	}
	if t, err := time.Parse(time.RFC3339Nano, updatedRaw); err == nil {
		g.UpdatedAt = t
	} else if t, err := time.Parse(time.RFC3339, updatedRaw); err == nil {
		g.UpdatedAt = t
	}
	return &g, nil
}
