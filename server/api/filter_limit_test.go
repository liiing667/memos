package api

import (
	stderrors "errors"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/usememos/memos/filter"
)

func TestInvalidFilterStatusIncludesConditionLimitDetails(t *testing.T) {
	t.Parallel()

	err := invalidFilterStatus(&filter.ConditionLimitError{Count: filter.MaxFilterConditions + 1, Limit: filter.MaxFilterConditions})
	st, ok := status.FromError(err)
	require.True(t, ok)
	require.Equal(t, codes.InvalidArgument, st.Code())
	require.Contains(t, st.Message(), "invalid filter:")
	require.Contains(t, st.Message(), "exceeds the maximum")

	var info *errdetails.ErrorInfo
	for _, detail := range st.Details() {
		if candidate, ok := detail.(*errdetails.ErrorInfo); ok {
			info = candidate
			break
		}
	}
	require.NotNil(t, info)
	require.Equal(t, reasonFilterConditionLimitExceeded, info.GetReason())
	require.Equal(t, "memos.api", info.GetDomain())
	require.Equal(t, "101", info.GetMetadata()["count"])
	require.Equal(t, "100", info.GetMetadata()["limit"])
}

func TestInvalidFilterStatusKeepsOrdinaryCompileErrorsInvalidArgument(t *testing.T) {
	t.Parallel()

	err := invalidFilterStatus(stderrors.New("unexpected token"))
	st, ok := status.FromError(err)
	require.True(t, ok)
	require.Equal(t, codes.InvalidArgument, st.Code())
	require.Contains(t, st.Message(), "invalid filter: unexpected token")
	require.Empty(t, st.Details())
}
