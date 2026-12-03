package postgres

import (
	"context"
	"database/sql"
	"strings"

	"github.com/pkg/errors"

	"github.com/usememos/memos/store"
)

const emailOutboxColumns = "id, created_ts, updated_ts, kind, status, config, message, attempts, max_attempts, next_retry_ts, last_error"

func scanEmailOutbox(row interface {
	Scan(dest ...any) error
}) (*store.EmailOutbox, error) {
	outbox := &store.EmailOutbox{}
	if err := row.Scan(
		&outbox.ID,
		&outbox.CreatedTs,
		&outbox.UpdatedTs,
		&outbox.Kind,
		&outbox.Status,
		&outbox.ConfigJSON,
		&outbox.MessageJSON,
		&outbox.Attempts,
		&outbox.MaxAttempts,
		&outbox.NextRetryTs,
		&outbox.LastError,
	); err != nil {
		return nil, err
	}
	return outbox, nil
}

func (d *DB) CreateEmailOutbox(ctx context.Context, create *store.CreateEmailOutbox) (*store.EmailOutbox, error) {
	maxAttempts := create.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = store.DefaultEmailMaxAttempts
	}
	stmt := "INSERT INTO email_outbox (kind, status, config, message, max_attempts, next_retry_ts) VALUES ($1, $2, $3, $4, $5, $6) RETURNING " + emailOutboxColumns
	row := d.db.QueryRowContext(ctx, stmt,
		create.Kind, store.EmailOutboxPending, create.ConfigJSON, create.MessageJSON, maxAttempts, create.NextRetryTs)
	outbox, err := scanEmailOutbox(row)
	if err != nil {
		return nil, errors.Wrap(err, "failed to create email outbox")
	}
	return outbox, nil
}

func (d *DB) ListEmailOutboxes(ctx context.Context, find *store.FindEmailOutbox) ([]*store.EmailOutbox, error) {
	where, args := []string{"1 = 1"}, []any{}
	if find.ID != nil {
		args = append(args, *find.ID)
		where = append(where, "id = "+placeholder(len(args)))
	}
	if find.Status != nil {
		args = append(args, string(*find.Status))
		where = append(where, "status = "+placeholder(len(args)))
	}
	if find.Kind != nil {
		args = append(args, string(*find.Kind))
		where = append(where, "kind = "+placeholder(len(args)))
	}
	if find.DueOnly {
		args = append(args, string(store.EmailOutboxPending), store.NowUnixTs())
		where = append(where, "status = "+placeholder(len(args)-1)+" AND next_retry_ts <= "+placeholder(len(args)))
	}

	query := "SELECT " + emailOutboxColumns + " FROM email_outbox WHERE " + strings.Join(where, " AND ") + " ORDER BY id"
	if find.Limit != nil {
		args = append(args, *find.Limit)
		query += " LIMIT " + placeholder(len(args))
	}
	rows, err := d.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, errors.Wrap(err, "failed to list email outbox")
	}
	defer rows.Close()

	list := []*store.EmailOutbox{}
	for rows.Next() {
		outbox, err := scanEmailOutbox(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, outbox)
	}
	return list, rows.Err()
}

func (d *DB) UpdateEmailOutbox(ctx context.Context, update *store.UpdateEmailOutbox) error {
	set := []string{"updated_ts = $1"}
	args := []any{store.NowUnixTs()}
	if update.Status != nil {
		args = append(args, string(*update.Status))
		set = append(set, "status = "+placeholder(len(args)))
	}
	if update.Attempts != nil {
		args = append(args, *update.Attempts)
		set = append(set, "attempts = "+placeholder(len(args)))
	}
	if update.NextRetryTs != nil {
		args = append(args, *update.NextRetryTs)
		set = append(set, "next_retry_ts = "+placeholder(len(args)))
	}
	if update.LastError != nil {
		args = append(args, *update.LastError)
		set = append(set, "last_error = "+placeholder(len(args)))
	}
	args = append(args, update.ID)
	result, err := d.db.ExecContext(ctx, "UPDATE email_outbox SET "+strings.Join(set, ", ")+" WHERE id = "+placeholder(len(args)), args...)
	if err != nil {
		return errors.Wrap(err, "failed to update email outbox")
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return errors.Wrap(err, "failed to read email outbox update result")
	}
	if affected == 0 {
		return errors.Errorf("email outbox %d not found", update.ID)
	}
	return nil
}

func (d *DB) ReclaimStuckSendingEmails(ctx context.Context) (int64, error) {
	result, err := d.db.ExecContext(ctx,
		"UPDATE email_outbox SET status = $1, updated_ts = $2 WHERE status = $3",
		store.EmailOutboxPending, store.NowUnixTs(), store.EmailOutboxSending)
	if err != nil {
		return 0, errors.Wrap(err, "failed to reclaim stuck email outbox rows")
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return 0, errors.Wrap(err, "failed to read reclaimed email outbox count")
	}
	return affected, nil
}

func (d *DB) ClaimDueEmailOutbox(ctx context.Context) (*store.EmailOutbox, error) {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, errors.Wrap(err, "failed to begin email outbox claim transaction")
	}
	defer func() {
		if tx != nil {
			_ = tx.Rollback()
		}
	}()

	// SKIP LOCKED lets multiple workers drain the queue in parallel without
	// contending on the same due row; the status predicate excludes rows that
	// were already claimed or delivered.
	selectStmt := "SELECT " + emailOutboxColumns +
		" FROM email_outbox WHERE status = $1 AND next_retry_ts <= $2 ORDER BY id LIMIT 1 FOR UPDATE SKIP LOCKED"
	row := tx.QueryRowContext(ctx, selectStmt, store.EmailOutboxPending, store.NowUnixTs())
	outbox, err := scanEmailOutbox(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, errors.Wrap(err, "failed to select due email outbox")
	}

	attempts := outbox.Attempts + 1
	if _, err := tx.ExecContext(ctx,
		"UPDATE email_outbox SET status = $1, attempts = $2, updated_ts = $3 WHERE id = $4",
		store.EmailOutboxSending, attempts, store.NowUnixTs(), outbox.ID); err != nil {
		return nil, errors.Wrap(err, "failed to claim email outbox")
	}
	if err := tx.Commit(); err != nil {
		return nil, errors.Wrap(err, "failed to commit email outbox claim")
	}
	tx = nil
	outbox.Status = store.EmailOutboxSending
	outbox.Attempts = attempts
	return outbox, nil
}
