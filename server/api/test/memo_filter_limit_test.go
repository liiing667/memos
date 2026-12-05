package test

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/usememos/memos/filter"
	apipb "github.com/usememos/memos/proto/gen/api"
)

func overLimitFilterExpression() string {
	conditions := make([]string, filter.MaxFilterConditions+1)
	for i := range conditions {
		conditions[i] = `content.contains("duplicate")`
	}
	return strings.Join(conditions, " || ")
}

func requireFilterConditionLimitError(t *testing.T, err error) {
	t.Helper()
	require.Error(t, err)

	st, ok := status.FromError(err)
	require.True(t, ok)
	require.Equal(t, codes.InvalidArgument, st.Code())

	var info *errdetails.ErrorInfo
	for _, detail := range st.Details() {
		if candidate, ok := detail.(*errdetails.ErrorInfo); ok {
			info = candidate
			break
		}
	}
	require.NotNil(t, info)
	require.Equal(t, "FILTER_CONDITION_LIMIT_EXCEEDED", info.GetReason())
	require.Equal(t, strconv.Itoa(filter.MaxFilterConditions+1), info.GetMetadata()["count"])
	require.Equal(t, strconv.Itoa(filter.MaxFilterConditions), info.GetMetadata()["limit"])
	require.Contains(t, st.Message(), "exceeds the maximum")
}

func TestMemoViewFilterConditionLimit(t *testing.T) {
	ctx := context.Background()
	ts := NewTestService(t)
	defer ts.Cleanup()

	user, err := ts.CreateRegularUser(ctx, "filter-limit-user")
	require.NoError(t, err)
	userCtx := ts.CreateUserContext(ctx, user.ID)
	parent := fmt.Sprintf("users/%s", user.Username)
	overLimitFilter := overLimitFilterExpression()

	t.Run("create rejects and does not store the filter", func(t *testing.T) {
		_, err := ts.Service.CreateMemoView(userCtx, &apipb.CreateMemoViewRequest{
			Parent: parent,
			MemoView: &apipb.MemoView{
				Title:  "Over limit subscription",
				Filter: overLimitFilter,
			},
		})
		requireFilterConditionLimitError(t, err)

		listResp, err := ts.Service.ListMemoViews(userCtx, &apipb.ListMemoViewsRequest{Parent: parent})
		require.NoError(t, err)
		require.Empty(t, listResp.MemoViews)
	})

	t.Run("update rejects and keeps the previous filter", func(t *testing.T) {
		created, err := ts.Service.CreateMemoView(userCtx, &apipb.CreateMemoViewRequest{
			Parent: parent,
			MemoView: &apipb.MemoView{
				Title:  "Replaceable view",
				Filter: "pinned",
			},
		})
		require.NoError(t, err)

		_, err = ts.Service.UpdateMemoView(userCtx, &apipb.UpdateMemoViewRequest{
			MemoView: &apipb.MemoView{
				Name:   created.Name,
				Filter: overLimitFilter,
			},
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"filter"}},
		})
		requireFilterConditionLimitError(t, err)

		listResp, err := ts.Service.ListMemoViews(userCtx, &apipb.ListMemoViewsRequest{Parent: parent})
		require.NoError(t, err)
		require.Len(t, listResp.MemoViews, 1)
		require.Equal(t, "pinned", listResp.MemoViews[0].Filter)
	})

	t.Run("list query rejects before the store executes", func(t *testing.T) {
		_, err := ts.Service.ListMemos(userCtx, &apipb.ListMemosRequest{Filter: overLimitFilter})
		requireFilterConditionLimitError(t, err)
	})

	t.Run("short combined filter remains valid", func(t *testing.T) {
		shortFilter := "has_link || has_code"
		created, err := ts.Service.CreateMemoView(userCtx, &apipb.CreateMemoViewRequest{
			Parent: parent,
			MemoView: &apipb.MemoView{
				Title:  "Short combination",
				Filter: shortFilter,
			},
		})
		require.NoError(t, err)
		require.Equal(t, shortFilter, created.Filter)

		listResp, err := ts.Service.ListMemos(userCtx, &apipb.ListMemosRequest{Filter: shortFilter})
		require.NoError(t, err)
		require.Empty(t, listResp.Memos)
	})
}
