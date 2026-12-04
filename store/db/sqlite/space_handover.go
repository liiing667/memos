package sqlite

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/pkg/errors"

	"github.com/usememos/memos/store"
)

const sqliteSpaceHandoverColumns = `id, uid, space_id, from_user_id, to_user_id, status, created_ts, resolved_ts`

func scanSQLiteSpaceHandover(row interface{ Scan(...any) error }, h *store.SpaceHandover) error {
	return row.Scan(&h.ID, &h.UID, &h.SpaceID, &h.FromUserID, &h.ToUserID, &h.Status, &h.CreatedTs, &h.ResolvedTs)
}

func getSQLiteSpaceHandover(ctx context.Context, q dbExecutor, id int32) (*store.SpaceHandover, error) {
	h := &store.SpaceHandover{}
	err := scanSQLiteSpaceHandover(q.QueryRowContext(ctx,
		`SELECT `+sqliteSpaceHandoverColumns+` FROM space_handover WHERE id = ?`, id), h)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrSpaceHandoverNotFound
	}
	if err != nil {
		return nil, errors.Wrap(err, "failed to get space handover")
	}
	return h, nil
}

func getSQLiteActiveSpaceMemberRole(ctx context.Context, q dbExecutor, spaceID, userID int32) (store.SpaceMemberRole, error) {
	var role store.SpaceMemberRole
	err := q.QueryRowContext(ctx, `SELECT sm.role FROM space_member sm
		JOIN user u ON u.id = sm.user_id
		WHERE sm.space_id = ? AND sm.user_id = ? AND sm.status = ? AND u.row_status = 'NORMAL'`,
		spaceID, userID, store.SpaceMemberStatusActive).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", store.ErrSpaceMemberNotFound
	}
	return role, err
}

func (d *DB) CreateSpaceHandover(ctx context.Context, create *store.CreateSpaceHandover, actorUserID int32) (*store.SpaceHandover, error) {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, errors.Wrap(err, "failed to start space handover create transaction")
	}
	defer func() { _ = tx.Rollback() }()

	if err := authorizeSQLiteSpaceAdmin(ctx, tx, create.SpaceID, actorUserID); err != nil {
		return nil, err
	}
	if create.FromUserID != actorUserID {
		return nil, store.ErrSpacePermissionDenied
	}
	toRole, err := getSQLiteActiveSpaceMemberRole(ctx, tx, create.SpaceID, create.ToUserID)
	if errors.Is(err, store.ErrSpaceMemberNotFound) {
		return nil, store.ErrSpaceHandoverTargetInvalid
	}
	if err != nil {
		return nil, err
	}
	// The successor must be a regular member; an already-admin target would
	// make the transfer semantics ambiguous.
	if toRole != store.SpaceMemberRoleUser {
		return nil, store.ErrSpaceHandoverTargetInvalid
	}

	h := &store.SpaceHandover{}
	now := time.Now().Unix()
	err = scanSQLiteSpaceHandover(tx.QueryRowContext(ctx, `INSERT INTO space_handover
		(uid, space_id, from_user_id, to_user_id, status, created_ts, resolved_ts)
		VALUES (?, ?, ?, ?, ?, ?, 0)
		RETURNING `+sqliteSpaceHandoverColumns,
		create.UID, create.SpaceID, create.FromUserID, create.ToUserID, store.SpaceHandoverStatusPending, now), h)
	if err != nil {
		if isSQLiteUniqueViolation(err) {
			return nil, store.ErrSpaceHandoverAlreadyPending
		}
		return nil, errors.Wrap(err, "failed to create space handover")
	}
	if err := tx.Commit(); err != nil {
		return nil, errors.Wrap(err, "failed to commit space handover create")
	}
	return h, nil
}

func (d *DB) ListSpaceHandovers(ctx context.Context, find *store.FindSpaceHandover) ([]*store.SpaceHandover, error) {
	where, args := []string{"1 = 1"}, []any{}
	if find.ID != nil {
		where, args = append(where, "id = ?"), append(args, *find.ID)
	}
	if len(find.IDList) > 0 {
		marks := make([]string, len(find.IDList))
		for i, id := range find.IDList {
			marks[i] = "?"
			args = append(args, id)
		}
		where = append(where, "id IN ("+strings.Join(marks, ", ")+")")
	}
	if find.UID != nil {
		where, args = append(where, "uid = ?"), append(args, *find.UID)
	}
	if find.SpaceID != nil {
		where, args = append(where, "space_id = ?"), append(args, *find.SpaceID)
	}
	if find.ToUserID != nil {
		where, args = append(where, "to_user_id = ?"), append(args, *find.ToUserID)
	}
	if find.FromUserID != nil {
		where, args = append(where, "from_user_id = ?"), append(args, *find.FromUserID)
	}
	if find.Status != nil {
		where, args = append(where, "status = ?"), append(args, *find.Status)
	}
	if find.ViewerUserID != nil {
		where = append(where, `(to_user_id = ? OR from_user_id = ? OR EXISTS (
			SELECT 1 FROM space_member viewer
			JOIN user viewer_user ON viewer_user.id = viewer.user_id
			WHERE viewer.space_id = space_handover.space_id AND viewer.user_id = ?
				AND viewer.status = 'ACTIVE' AND viewer.role = 'ADMIN' AND viewer_user.row_status = 'NORMAL'
		))`)
		args = append(args, *find.ViewerUserID, *find.ViewerUserID, *find.ViewerUserID)
	}
	query := `SELECT ` + sqliteSpaceHandoverColumns + ` FROM space_handover
		WHERE ` + joinWhere(where) + ` ORDER BY id DESC`
	query = appendSQLiteLimit(query, find.Limit, find.Offset)
	rows, err := d.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	handovers := []*store.SpaceHandover{}
	for rows.Next() {
		h := &store.SpaceHandover{}
		if err := scanSQLiteSpaceHandover(rows, h); err != nil {
			return nil, err
		}
		handovers = append(handovers, h)
	}
	return handovers, rows.Err()
}

func joinWhere(where []string) string {
	out := ""
	for i, clause := range where {
		if i > 0 {
			out += " AND "
		}
		out += clause
	}
	return out
}

func (d *DB) AcceptSpaceHandover(ctx context.Context, accept *store.AcceptSpaceHandover) (*store.SpaceHandover, *store.SpaceMember, error) {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, errors.Wrap(err, "failed to start handover accept transaction")
	}
	defer func() { _ = tx.Rollback() }()

	h, err := getSQLiteSpaceHandover(ctx, tx, accept.ID)
	if err != nil {
		return nil, nil, err
	}
	if h.Status != store.SpaceHandoverStatusPending {
		return nil, nil, store.ErrSpaceHandoverNotPending
	}
	if h.ToUserID != accept.ActorUserID {
		return nil, nil, store.ErrSpacePermissionDenied
	}
	if _, err := getSQLiteActiveSpaceMemberRole(ctx, tx, h.SpaceID, h.ToUserID); err != nil {
		if errors.Is(err, store.ErrSpaceMemberNotFound) {
			return nil, nil, store.ErrSpaceHandoverTargetInvalid
		}
		return nil, nil, err
	}
	// The outgoing administrator may have been concurrently demoted by another
	// admin in a multi-admin Space; a missing or USER role is tolerated.
	fromRole, err := getSQLiteActiveSpaceMemberRole(ctx, tx, h.SpaceID, h.FromUserID)
	if errors.Is(err, store.ErrSpaceMemberNotFound) {
		fromRole = ""
	} else if err != nil {
		return nil, nil, err
	}

	now := time.Now().Unix()
	// Compare-and-set on the handover state linearizes accept/reject/cancel.
	result, err := tx.ExecContext(ctx, `UPDATE space_handover SET status = ?, resolved_ts = ?
		WHERE id = ? AND status = ?`, store.SpaceHandoverStatusAccepted, now, h.ID, store.SpaceHandoverStatusPending)
	if err != nil {
		return nil, nil, errors.Wrap(err, "failed to resolve space handover")
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return nil, nil, err
	}
	if affected == 0 {
		return nil, nil, store.ErrSpaceHandoverNotPending
	}

	// Atomic role swap: promote the successor first so the Space always has at
	// least one ADMIN once the transaction commits, then demote the outgoing
	// administrator only while they still hold ADMIN.
	if _, err := tx.ExecContext(ctx, `UPDATE space_member SET role = ?
		WHERE space_id = ? AND user_id = ? AND status = ?`,
		store.SpaceMemberRoleAdmin, h.SpaceID, h.ToUserID, store.SpaceMemberStatusActive); err != nil {
		return nil, nil, errors.Wrap(err, "failed to promote handover successor")
	}
	if fromRole == store.SpaceMemberRoleAdmin {
		if _, err := tx.ExecContext(ctx, `UPDATE space_member SET role = ?
			WHERE space_id = ? AND user_id = ? AND status = ? AND role = ?`,
			store.SpaceMemberRoleUser, h.SpaceID, h.FromUserID, store.SpaceMemberStatusActive, store.SpaceMemberRoleAdmin); err != nil {
			return nil, nil, errors.Wrap(err, "failed to demote outgoing handover admin")
		}
	}

	finalRole, err := getSQLiteActiveSpaceMemberRole(ctx, tx, h.SpaceID, h.ToUserID)
	if err != nil {
		return nil, nil, err
	}
	member := &store.SpaceMember{SpaceID: h.SpaceID, UserID: h.ToUserID, Role: finalRole}
	updated, err := getSQLiteSpaceHandover(ctx, tx, h.ID)
	if err != nil {
		return nil, nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, nil, errors.Wrap(err, "failed to commit handover acceptance")
	}
	return updated, member, nil
}

func (d *DB) RejectSpaceHandover(ctx context.Context, reject *store.RejectSpaceHandover) (*store.SpaceHandover, error) {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, errors.Wrap(err, "failed to start handover reject transaction")
	}
	defer func() { _ = tx.Rollback() }()

	h, err := getSQLiteSpaceHandover(ctx, tx, reject.ID)
	if err != nil {
		return nil, err
	}
	if h.Status != store.SpaceHandoverStatusPending {
		return nil, store.ErrSpaceHandoverNotPending
	}
	if h.ToUserID != reject.ActorUserID {
		return nil, store.ErrSpacePermissionDenied
	}
	result, err := tx.ExecContext(ctx, `UPDATE space_handover SET status = ?, resolved_ts = ?
		WHERE id = ? AND status = ?`, store.SpaceHandoverStatusRejected, time.Now().Unix(), h.ID, store.SpaceHandoverStatusPending)
	if err != nil {
		return nil, errors.Wrap(err, "failed to reject space handover")
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return nil, err
	}
	if affected == 0 {
		return nil, store.ErrSpaceHandoverNotPending
	}
	updated, err := getSQLiteSpaceHandover(ctx, tx, h.ID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, errors.Wrap(err, "failed to commit handover rejection")
	}
	return updated, nil
}

func (d *DB) CancelSpaceHandover(ctx context.Context, cancel *store.CancelSpaceHandover) (*store.SpaceHandover, error) {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, errors.Wrap(err, "failed to start handover cancel transaction")
	}
	defer func() { _ = tx.Rollback() }()

	h, err := getSQLiteSpaceHandover(ctx, tx, cancel.ID)
	if err != nil {
		return nil, err
	}
	if h.Status != store.SpaceHandoverStatusPending {
		return nil, store.ErrSpaceHandoverNotPending
	}
	if err := authorizeSQLiteSpaceAdmin(ctx, tx, h.SpaceID, cancel.ActorUserID); err != nil {
		return nil, err
	}
	result, err := tx.ExecContext(ctx, `UPDATE space_handover SET status = ?, resolved_ts = ?
		WHERE id = ? AND status = ?`, store.SpaceHandoverStatusCancelled, time.Now().Unix(), h.ID, store.SpaceHandoverStatusPending)
	if err != nil {
		return nil, errors.Wrap(err, "failed to cancel space handover")
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return nil, err
	}
	if affected == 0 {
		return nil, store.ErrSpaceHandoverNotPending
	}
	updated, err := getSQLiteSpaceHandover(ctx, tx, h.ID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, errors.Wrap(err, "failed to commit handover cancellation")
	}
	return updated, nil
}
