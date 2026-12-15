package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"time"
)

const (
	DefaultAuditDays = 30
	DefaultAuditMax  = 10_000
	defaultLogPage   = 100
	auditDayMillis   = int64(24 * time.Hour / time.Millisecond)
	auditCutoffSQL   = `? - (SELECT days FROM audit_policy WHERE id = 1) * ?`
)

// Entry is structured audit data. Callers must supply only allowlisted, redacted
// details and safe labels. Never forward raw records, environment values or errors.
// ID is assigned by SQLite. A zero Time uses the current UTC time.
type Entry struct {
	ID       int64             `json:"id"`
	Time     time.Time         `json:"time"`
	Action   string            `json:"action"`
	Kind     string            `json:"kind,omitempty"`
	TargetID string            `json:"targetId,omitempty"`
	Result   string            `json:"result,omitempty"`
	Details  map[string]string `json:"details,omitempty"`
}

// Audit inserts an entry and enforces the stored retention policy in one transaction.
func (s *Store) Audit(ctx context.Context, entry Entry) error {
	if !validKey(entry.Action) {
		return errors.New("audit action is required")
	}
	now := time.Now()
	if entry.Time.IsZero() {
		entry.Time = now
	}
	if entry.Time.After(now) {
		return errors.New("audit time cannot be in the future")
	}
	details, err := json.Marshal(entry.Details)
	if err != nil {
		return err
	}
	return s.transactNoSeq(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO audit_log (at, action, kind, target_id, result, details)
			VALUES (?, ?, ?, ?, ?, ?)`, entry.Time.UnixMilli(), entry.Action, entry.Kind, entry.TargetID, entry.Result, details); err != nil {
			return err
		}
		return prune(ctx, tx, now)
	})
}

const auditSelectSQL = `SELECT id, at, action, kind, target_id, result, details
	FROM audit_log WHERE at >= (` + auditCutoffSQL + `) ORDER BY at DESC, id DESC`

// AuditFilter narrows retained audit logs directly in SQLite.
type AuditFilter struct {
	Category     string
	Result       string
	HideReadOnly bool
}

// LogsFiltered returns retained entries matching filter, newest first, along with
// the total matching count across all pages.
func (s *Store) LogsFiltered(ctx context.Context, limit, offset int, filter AuditFilter) ([]Entry, int, error) {
	if limit < 0 || offset < 0 {
		return nil, 0, errors.New("log limit and offset cannot be negative")
	}
	if limit == 0 {
		limit = defaultLogPage
	}
	where := `WHERE at >= (` + auditCutoffSQL + `)`
	args := []any{time.Now().UnixMilli(), auditDayMillis}
	switch filter.Category {
	case "config":
		where += ` AND action LIKE 'config\_%' ESCAPE '\'`
	case "middleware":
		where += ` AND action LIKE 'middleware\_%' ESCAPE '\'`
	case "scene":
		where += ` AND action LIKE 'scene\_%' ESCAPE '\'`
	case "env":
		where += ` AND action LIKE 'env\_%' ESCAPE '\'`
	}
	switch filter.Result {
	case "ok":
		where += ` AND result IN ('OK', '成功')`
	case "err":
		where += ` AND result NOT IN ('OK', '成功')`
	}
	if filter.HideReadOnly {
		where += ` AND action NOT IN ('config_list', 'middleware_list', 'middleware_detect', 'scene_list', 'env_list')`
	}

	var total int
	if err := s.readerDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log `+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	pageArgs := append(append([]any(nil), args...), limit, offset)
	rows, err := s.readerDB().QueryContext(ctx, `SELECT id, at, action, kind, target_id, result, details FROM audit_log `+where+` ORDER BY at DESC, id DESC LIMIT ? OFFSET ?`, pageArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	entries := make([]Entry, 0)
	for rows.Next() {
		entry, err := scanAuditEntry(rows)
		if err != nil {
			return nil, 0, err
		}
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return entries, total, nil
}

// Logs returns newest entries first, using ID to break timestamp ties.
// A zero limit requests the default page size.
func (s *Store) Logs(ctx context.Context, limit, offset int) ([]Entry, error) {
	entries, _, err := s.LogsFiltered(ctx, limit, offset, AuditFilter{})
	return entries, err
}

// ExportAudit writes the retained entries as JSONL in Logs order, from a single
// read snapshot. If it returns an error, w may already contain partial output.
func (s *Store) ExportAudit(ctx context.Context, w io.Writer) error {
	rows, err := s.auditRead.QueryContext(ctx, auditSelectSQL, time.Now().UnixMilli(), auditDayMillis)
	if err != nil {
		return err
	}
	defer rows.Close()
	encoder := json.NewEncoder(w)
	for rows.Next() {
		entry, err := scanAuditEntry(rows)
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := encoder.Encode(entry); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return ctx.Err()
}

func scanAuditEntry(rows *sql.Rows) (Entry, error) {
	var entry Entry
	var at int64
	var details []byte
	if err := rows.Scan(&entry.ID, &at, &entry.Action, &entry.Kind, &entry.TargetID, &entry.Result, &details); err != nil {
		return Entry{}, err
	}
	entry.Time = time.UnixMilli(at).UTC()
	if err := json.Unmarshal(details, &entry.Details); err != nil {
		return Entry{}, err
	}
	return entry, nil
}

func (s *Store) ClearLogs(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM audit_log`)
	return err
}

// Prune stores and immediately applies the supplied retention bounds atomically.
// Zero resets that bound to its default; negative bounds are invalid.
func (s *Store) Prune(ctx context.Context, days, max int) error {
	if days < 0 || max < 0 {
		return errors.New("audit retention bounds cannot be negative")
	}
	if days == 0 {
		days = DefaultAuditDays
	}
	if max == 0 {
		max = DefaultAuditMax
	}
	return s.transactNoSeq(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE audit_policy SET days = ?, max_entries = ? WHERE id = 1`, days, max); err != nil {
			return err
		}
		return prune(ctx, tx, time.Now())
	})
}

func prune(ctx context.Context, tx *sql.Tx, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM audit_log WHERE at < (`+auditCutoffSQL+`)`, now.UnixMilli(), auditDayMillis); err != nil {
		return err
	}
	// The count is maintained by SQLite triggers; the index retrieves only the
	// oldest excess entries, without counting or skipping retained entries.
	var excess int64
	if err := tx.QueryRowContext(ctx, `SELECT entry_count - max_entries FROM audit_policy WHERE id = 1`).Scan(&excess); err != nil {
		return err
	}
	if excess <= 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM audit_log WHERE id IN
		(SELECT id FROM audit_log ORDER BY at ASC, id ASC LIMIT ?)`, excess)
	return err
}
