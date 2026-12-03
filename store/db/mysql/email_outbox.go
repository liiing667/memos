package mysql

import (
	"context"
	"database/sql"
	"strings"

	"github.com/pkg/errors"

	"github.com/usememos/memos/store"
)

const emailOutboxColumns = "`id`, `created_ts`, `updated_ts`, `kind`, `status`, `config`, `message`, `attempts`, `max_attempts`, `next_retry_ts`, `last_error`"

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
	stmt := "INSERT INTO `email_outbox` (`kind`, `status`, `config`, `message`, `max_attempts`, `next_retry_ts`) VALUES (?, ?, ?, ?, ?, ?)"
	result, err := d.db.ExecContext(ctx, stmt,
		create.Kind, store.EmailOutboxPending, create.ConfigJSON, create.MessageJSON, maxAttempts, create.NextRetryTs)
	if err != nil {
		return nil, errors.Wrap(err, "failed to create email outbox")
	}
	insertID, err := result.LastInsertId()
	if err != nil {
		return nil, errors.Wrap(err, "failed to read email outbox insert ID")
	}
	id := int32(insertID)
	rows, err := d.ListEmailOutboxes(ctx, &store.FindEmailOutbox{ID: &id})
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, errors.Errorf("email outbox %d not found after insert", id)
	}
	return rows[0], nil
}

func (d *DB) ListEmailOutboxes(ctx context.Context, find *store.FindEmailOutbox) ([]*store.EmailOutbox, error) {
	where, args := []string{"1 = 1"}, []any{}
	if find.ID != nil {
		where, args = append(where, "`id` = ?"), append(args, *find.ID)
	}
	if find.Status != nil {
		where, args = append(where, "`status` = ?"), append(args, string(*find.Status))
	}
	if find.Kind != nil {
		where, args = append(where, "`kind` = ?"), append(args, string(*find.Kind))
	}
	if find.DueOnly {
		where = append(where, "`status` = ? AND `next_retry_ts` <= ?")
		args = append(args, string(store.EmailOutboxPending), store.NowUnixTs())
	}

	query := "SELECT " + emailOutboxColumns + " FROM `email_outbox` WHERE " + strings.Join(where, " AND ") + " ORDER BY `id`"
	if find.Limit != nil {
		query += " LIMIT ?"
		args = append(args, *find.Limit)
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
	set := []string{"`updated_ts` = ?"}
	args := []any{store.NowUnixTs()}
	if update.Status != nil {
		set = append(set, "`status` = ?")
		args = append(args, string(*update.Status))
	}
	if update.Attempts != nil {
		set = append(set, "`attempts` = ?")
		args = append(args, *update.Attempts)
	}
	if update.NextRetryTs != nil {
		set = append(set, "`next_retry_ts` = ?")
		args = append(args, *update.NextRetryTs)
	}
	if update.LastError != nil {
		set = append(set, "`last_error` = ?")
		args = append(args, *update.LastError)
	}
	args = append(args, update.ID)
	result, err := d.db.ExecContext(ctx, "UPDATE `email_outbox` SET "+strings.Join(set, ", ")+" WHERE `id` = ?", args...)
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
		"UPDATE `email_outbox` SET `status` = ?, `updated_ts` = ? WHERE `status` = ?",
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

	// FOR UPDATE locks the chosen row so a concurrent worker blocks rather
	// than claiming the same email; the status predicate keeps SENT and
	// already-claimed rows out of the candidate set.
	selectStmt := "SELECT " + emailOutboxColumns + " FROM `email_outbox` WHERE `status` = ? AND `next_retry_ts` <= ? ORDER BY `id` LIMIT 1 FOR UPDATE SKIP LOCKED"
	row := tx.QueryRowContext(ctx, selectStmt, store.EmailOutboxPending, store.NowUnixTs())
	outbox, err := scanEmailOutbox(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, errors.Wrap(err, "failed to select due email outbox")
	}

	sending := store.EmailOutboxSending
	attempts := outbox.Attempts + 1
	if _, err := tx.ExecContext(ctx,
		"UPDATE `email_outbox` SET `status` = ?, `attempts` = ?, `updated_ts` = ? WHERE `id` = ?",
		sending, attempts, store.NowUnixTs(), outbox.ID); err != nil {
		return nil, errors.Wrap(err, "failed to claim email outbox")
	}
	if err := tx.Commit(); err != nil {
		return nil, errors.Wrap(err, "failed to commit email outbox claim")
	}
	tx = nil
	outbox.Status = sending
	outbox.Attempts = attempts
	return outbox, nil
}
