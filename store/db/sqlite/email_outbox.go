package sqlite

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
	stmt := "INSERT INTO `email_outbox` (`kind`, `status`, `config`, `message`, `max_attempts`, `next_retry_ts`) VALUES (?, ?, ?, ?, ?, ?) RETURNING " + emailOutboxColumns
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
	// The status predicate inside the UPDATE makes the claim atomic: a row
	// already moved to SENDING (or SENT) no longer matches, so two workers can
	// never claim the same email.
	stmt := "UPDATE `email_outbox` SET `status` = ?, `attempts` = `attempts` + 1, `updated_ts` = ? " +
		"WHERE `id` = (SELECT `id` FROM `email_outbox` WHERE `status` = ? AND `next_retry_ts` <= ? ORDER BY `id` LIMIT 1) " +
		"RETURNING " + emailOutboxColumns
	row := d.db.QueryRowContext(ctx, stmt, store.EmailOutboxSending, store.NowUnixTs(), store.EmailOutboxPending, store.NowUnixTs())
	outbox, err := scanEmailOutbox(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, errors.Wrap(err, "failed to claim due email outbox")
	}
	return outbox, nil
}
