package api

import (
	"context"

	"github.com/pkg/errors"

	"github.com/usememos/memos/core/exportbatch"
	"github.com/usememos/memos/core/memoexport"
	"github.com/usememos/memos/store"
)

// MemoExportBatchSource adapts Memos data loading and record conversion to the
// durable export-batch lifecycle. It does not change the streaming ordinary
// export route; both paths call writeMemoExportGeneration.
type MemoExportBatchSource struct {
	service *APIService
}

// NewMemoExportBatchSource creates the batch source backed by an API service.
func NewMemoExportBatchSource(service *APIService) exportbatch.Source {
	return &MemoExportBatchSource{service: service}
}

type memoExportBatchPlan struct {
	user   *store.User
	export *memoExportData
	byUID  map[string]*store.Memo
}

// Prepare loads every row needed for the queue once. Item keys are stable
// Memo UIDs, matching the records reopened from each published ZIP.
func (s *MemoExportBatchSource) Prepare(ctx context.Context, username string) (*exportbatch.Plan, error) {
	if s == nil || s.service == nil {
		return nil, errors.New("memo export batch source is unavailable")
	}
	user, err := s.service.Store.GetUser(ctx, &store.FindUser{Username: &username})
	if err != nil {
		return nil, errors.Wrap(err, "failed to get export batch user")
	}
	if user == nil {
		return nil, errors.Errorf("user %q not found", username)
	}
	exportData, err := s.service.loadMemoExportData(ctx, user)
	if err != nil {
		return nil, err
	}
	plan := &memoExportBatchPlan{
		user:   user,
		export: exportData,
		byUID:  make(map[string]*store.Memo, len(exportData.memos)),
	}
	items := make([]exportbatch.Item, 0, len(exportData.memos))
	for _, memo := range exportData.memos {
		plan.byUID[memo.UID] = memo
		items = append(items, exportbatch.Item{Key: memo.UID, Label: memo.UID})
	}
	return &exportbatch.Plan{Items: items, Source: plan}, nil
}

// WriteGeneration writes one checkpoint chunk into the manager-created ZIP
// writer. Attachment bytes and duplicate entry validation remain owned by
// memoexport.Writer exactly as in ordinary exports.
func (s *MemoExportBatchSource) WriteGeneration(
	ctx context.Context,
	plan any,
	writer *memoexport.Writer,
	request exportbatch.WriteRequest,
) error {
	batchPlan, ok := plan.(*memoExportBatchPlan)
	if !ok || batchPlan == nil {
		return errors.New("invalid memo export batch plan")
	}
	memos := make([]*store.Memo, 0, len(request.Items))
	for _, item := range request.Items {
		memo := batchPlan.byUID[item.Key]
		if memo == nil {
			return errors.Errorf("export batch item %q is no longer available", item.Key)
		}
		memos = append(memos, memo)
	}
	return s.service.writeMemoExportGeneration(ctx, batchPlan.user, batchPlan.export, writer, request.ExportTime, memos)
}
