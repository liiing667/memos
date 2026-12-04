package postgres

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/pkg/errors"

	"github.com/usememos/memos/store"
)

const postgresSpaceHandoverColumns = `id, uid, space_id, from_user_id, to_user_id, status, created_ts, resolved_ts`

func scanPostgresSpaceHandover(row postgresSpaceSummaryRowScanner, h *store.SpaceHandover) error {
	return row.Scan(&h.ID, &h.UID, &h.SpaceID, &h.FromUserID, &h.ToUserID, &h.Status, &h.CreatedTs, &h.ResolvedTs)
}

func getPostgresSpaceHandover(ctx context.Context, tx *sql.Tx, id int32, forUpdate bool) (*store.SpaceHandover, error) {
	query := `SELECT ` + postgresSpaceHandoverColumns + ` FROM space_handover WHERE id = $1`
	if forUpdate {
		query += " FOR UPDATE"
	}
	h := &store.SpaceHandover{}
	err := scanPostgresSpaceHandover(tx.QueryRowContext(ctx, query, id), h)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrSpaceHandoverNotFound
	}
	if err != nil {
		return nil, errors.Wrap(err, "failed to get space handover")
	}
	return h, nil
}

func getPostgresActiveSpaceMemberRole(ctx context.Context, tx *sql.Tx, spaceID, userID int32) (store.SpaceMemberRole, error) {
	var role store.SpaceMemberRole
	err := tx.QueryRowContext(ctx, `SELECT sm.role FROM space_member sm
		JOIN "user" u ON u.id = sm.user_id
		WHERE sm.space_id = $1 AND sm.user_id = $2 AND sm.status = $3 AND u.row_status = 'NORMAL'
		FOR UPDATE`, spaceID, userID, store.SpaceMemberStatusActive).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", store.ErrSpaceMemberNotFound
	}
	return role, err
}

func joinPostgresWhere(where []string) string {
	out := ""
	for i, clause := range where {
		if i > 0 {
			out += " AND "
		}
		out += clause
	}
	return out
}

func (d *DB) CreateSpaceHandover(ctx context.Context, create *store.CreateSpaceHandover, actorUserID int32) (*store.SpaceHandover, error) {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, errors.Wrap(err, "failed to start space handover create transaction")
	}
	defer func() { _ = tx.Rollback() }()

	if err := authorizePostgresSpaceAdmin(ctx, tx, create.SpaceID, actorUserID); err != nil {
		return nil, err
	}
	if create.FromUserID != actorUserID {
		return nil, store.ErrSpacePermissionDenied
	}
	if err := lockPostgresSpace(ctx, tx, create.SpaceID); err != nil {
		return nil, err
	}
	if err := lockPostgresActiveUser(ctx, tx, create.ToUserID); err != nil {
		return nil, store.ErrSpaceHandoverTargetInvalid
	}
	toRole, err := getPostgresActiveSpaceMemberRole(ctx, tx, create.SpaceID, create.ToUserID)
	if errors.Is(err, store.ErrSpaceMemberNotFound) {
		return nil, store.ErrSpaceHandoverTargetInvalid
	}
	if err != nil {
		return nil, err
	}
	if toRole != store.SpaceMemberRoleUser {
		return nil, store.ErrSpaceHandoverTargetInvalid
	}

	h := &store.SpaceHandover{}
	now := time.Now().Unix()
	err = scanPostgresSpaceHandover(tx.QueryRowContext(ctx, `INSERT INTO space_handover
		(uid, space_id, from_user_id, to_user_id, status, created_ts, resolved_ts)
		VALUES ($1, $2, $3, $4, $5, $6, 0)
		RETURNING `+postgresSpaceHandoverColumns,
		create.UID, create.SpaceID, create.FromUserID, create.ToUserID, store.SpaceHandoverStatusPending, now), h)
	if err != nil {
		if isPostgresUniqueViolation(err) {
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
	addEq := func(col string, value any) {
		args = append(args, value)
		where = append(where, col+" = "+placeholder(len(args)))
	}
	if find.ID != nil {
		addEq("id", *find.ID)
	}
	if len(find.IDList) > 0 {
		marks := make([]string, len(find.IDList))
		for i, id := range find.IDList {
			args = append(args, id)
			marks[i] = placeholder(len(args))
		}
		where = append(where, "id IN ("+strings.Join(marks, ", ")+")")
	}
	if find.UID != nil {
		addEq("uid", *find.UID)
	}
	if find.SpaceID != nil {
		addEq("space_id", *find.SpaceID)
	}
	if find.ToUserID != nil {
		addEq("to_user_id", *find.ToUserID)
	}
	if find.FromUserID != nil {
		addEq("from_user_id", *find.FromUserID)
	}
	if find.Status != nil {
		addEq("status", *find.Status)
	}
	if find.ViewerUserID != nil {
		args = append(args, *find.ViewerUserID, *find.ViewerUserID, *find.ViewerUserID)
		p1, p2, p3 := placeholder(len(args)-2), placeholder(len(args)-1), placeholder(len(args))
		where = append(where, `(to_user_id = `+p1+` OR from_user_id = `+p2+` OR EXISTS (
			SELECT 1 FROM space_member viewer
			JOIN "user" viewer_user ON viewer_user.id = viewer.user_id
			WHERE viewer.space_id = space_handover.space_id AND viewer.user_id = `+p3+`
				AND viewer.status = 'ACTIVE' AND viewer.role = 'ADMIN' AND viewer_user.row_status = 'NORMAL'
		))`)
	}
	query := `SELECT ` + postgresSpaceHandoverColumns + ` FROM space_handover WHERE ` + joinPostgresWhere(where) + ` ORDER BY id DESC`
	query = appendPostgresLimit(query, find.Limit, find.Offset)
	rows, err := d.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	handovers := []*store.SpaceHandover{}
	for rows.Next() {
		h := &store.SpaceHandover{}
		if err := scanPostgresSpaceHandover(rows, h); err != nil {
			return nil, err
		}
		handovers = append(handovers, h)
	}
	return handovers, rows.Err()
}

func (d *DB) AcceptSpaceHandover(ctx context.Context, accept *store.AcceptSpaceHandover) (*store.SpaceHandover, *store.SpaceMember, error) {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, errors.Wrap(err, "failed to start handover accept transaction")
	}
	defer func() { _ = tx.Rollback() }()

	h, err := getPostgresSpaceHandover(ctx, tx, accept.ID, true)
	if err != nil {
		return nil, nil, err
	}
	if h.Status != store.SpaceHandoverStatusPending {
		return nil, nil, store.ErrSpaceHandoverNotPending
	}
	if h.ToUserID != accept.ActorUserID {
		return nil, nil, store.ErrSpacePermissionDenied
	}
	if _, err := getPostgresActiveSpaceMemberRole(ctx, tx, h.SpaceID, h.ToUserID); err != nil {
		if errors.Is(err, store.ErrSpaceMemberNotFound) {
			return nil, nil, store.ErrSpaceHandoverTargetInvalid
		}
		return nil, nil, err
	}
	fromRole, err := getPostgresActiveSpaceMemberRole(ctx, tx, h.SpaceID, h.FromUserID)
	if errors.Is(err, store.ErrSpaceMemberNotFound) {
		fromRole = ""
	} else if err != nil {
		return nil, nil, err
	}

	result, err := tx.ExecContext(ctx, `UPDATE space_handover SET status = $1, resolved_ts = $2
		WHERE id = $3 AND status = $4`, store.SpaceHandoverStatusAccepted, time.Now().Unix(), h.ID, store.SpaceHandoverStatusPending)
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

	if _, err := tx.ExecContext(ctx, `UPDATE space_member SET role = $1
		WHERE space_id = $2 AND user_id = $3 AND status = $4`,
		store.SpaceMemberRoleAdmin, h.SpaceID, h.ToUserID, store.SpaceMemberStatusActive); err != nil {
		return nil, nil, errors.Wrap(err, "failed to promote handover successor")
	}
	if fromRole == store.SpaceMemberRoleAdmin {
		if _, err := tx.ExecContext(ctx, `UPDATE space_member SET role = $1
			WHERE space_id = $2 AND user_id = $3 AND status = $4 AND role = $5`,
			store.SpaceMemberRoleUser, h.SpaceID, h.FromUserID, store.SpaceMemberStatusActive, store.SpaceMemberRoleAdmin); err != nil {
			return nil, nil, errors.Wrap(err, "failed to demote outgoing handover admin")
		}
	}
	finalRole, err := getPostgresActiveSpaceMemberRole(ctx, tx, h.SpaceID, h.ToUserID)
	if err != nil {
		return nil, nil, err
	}
	member := &store.SpaceMember{SpaceID: h.SpaceID, UserID: h.ToUserID, Role: finalRole}
	updated, err := getPostgresSpaceHandover(ctx, tx, h.ID, false)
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

	h, err := getPostgresSpaceHandover(ctx, tx, reject.ID, true)
	if err != nil {
		return nil, err
	}
	if h.Status != store.SpaceHandoverStatusPending {
		return nil, store.ErrSpaceHandoverNotPending
	}
	if h.ToUserID != reject.ActorUserID {
		return nil, store.ErrSpacePermissionDenied
	}
	result, err := tx.ExecContext(ctx, `UPDATE space_handover SET status = $1, resolved_ts = $2
		WHERE id = $3 AND status = $4`, store.SpaceHandoverStatusRejected, time.Now().Unix(), h.ID, store.SpaceHandoverStatusPending)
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
	updated, err := getPostgresSpaceHandover(ctx, tx, h.ID, false)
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

	h, err := getPostgresSpaceHandover(ctx, tx, cancel.ID, true)
	if err != nil {
		return nil, err
	}
	if h.Status != store.SpaceHandoverStatusPending {
		return nil, store.ErrSpaceHandoverNotPending
	}
	if err := authorizePostgresSpaceAdmin(ctx, tx, h.SpaceID, cancel.ActorUserID); err != nil {
		return nil, err
	}
	result, err := tx.ExecContext(ctx, `UPDATE space_handover SET status = $1, resolved_ts = $2
		WHERE id = $3 AND status = $4`, store.SpaceHandoverStatusCancelled, time.Now().Unix(), h.ID, store.SpaceHandoverStatusPending)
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
	updated, err := getPostgresSpaceHandover(ctx, tx, h.ID, false)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, errors.Wrap(err, "failed to commit handover cancellation")
	}
	return updated, nil
}
