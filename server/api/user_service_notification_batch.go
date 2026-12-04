package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/usememos/memos/internal/httphandler"
	apipb "github.com/usememos/memos/proto/gen/api"
	"github.com/usememos/memos/server/auth"
)

const (
	// userNotificationBatchUpdateProcedure identifies the batch write for rate
	// limiting and logs. The native JSON route mirrors the Google-style custom
	// method used by the inbox batch UI and black-box HTTP contract.
	userNotificationBatchUpdateProcedure = "/memos.api.UserService/BatchUpdateUserNotifications"
	userNotificationBatchUpdateSuffix    = "/notifications:batchUpdate"
	// maxUserNotificationBatchSize keeps a comment peak's dozens of items well
	// within one request while bounding per-item authorization and conversion work.
	maxUserNotificationBatchSize = 500
)

type batchUpdateUserNotificationsRequestJSON struct {
	Names  []string `json:"names"`
	Status string   `json:"status"`
}

type batchUpdateUserNotificationResultJSON struct {
	Name         string          `json:"name"`
	OK           bool            `json:"ok"`
	Outcome      string          `json:"outcome"`
	Retryable    bool            `json:"retryable"`
	Status       string          `json:"status,omitempty"`
	Code         string          `json:"code,omitempty"`
	Message      string          `json:"message,omitempty"`
	Notification json.RawMessage `json:"notification,omitempty"`
}

type batchUpdateUserNotificationsResponseJSON struct {
	Results        []batchUpdateUserNotificationResultJSON `json:"results"`
	SucceededCount int                                     `json:"succeededCount"`
	FailedCount    int                                     `json:"failedCount"`
	SkippedCount   int                                     `json:"skippedCount"`
	RequestedCount int                                     `json:"requestedCount"`
}

func isUserNotificationBatchUpdatePath(requestPath string) bool {
	return strings.HasPrefix(requestPath, "/api/users/") && strings.HasSuffix(requestPath, userNotificationBatchUpdateSuffix)
}

// serveUserNotificationBatchUpdateHTTP freezes the explicit resource names sent
// by the client and updates each notification through the same ownership and
// access checks as the single-item RPC. Item failures are returned in the
// per-item result set so a retry can target only the names that did not commit.
func (s *APIService) serveUserNotificationBatchUpdateHTTP(w http.ResponseWriter, r *http.Request) {
	setAPIResponseNoStoreHeaders(w.Header())

	authorizer := NewAuthorizer(s.Store, s.Secret).WithRateLimiter(s.RateLimiter)
	authResult := authorizer.Authenticate(r.Context(), r.Header.Get("Authorization"))
	if authResult == nil {
		writeGatewayAuthorizationError(w, ErrUnauthenticated)
		return
	}
	if throttleErr := authorizer.Throttle(r.Context(), userNotificationBatchUpdateProcedure, authResult); throttleErr != nil {
		writeGatewayStatusError(w, throttleErr)
		return
	}

	ctx := auth.ApplyToContext(r.Context(), authResult)
	r = r.WithContext(ctx)

	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		httphandler.WriteError(w, r, &httphandler.Error{Code: http.StatusMethodNotAllowed, Message: "method not allowed"})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxGeneralRequestBytes)
	var request batchUpdateUserNotificationsRequestJSON
	decoder := json.NewDecoder(r.Body)
	if err := decoder.Decode(&request); err != nil {
		writeGatewayStatusError(w, status.Errorf(codes.InvalidArgument, "invalid batch request body: %v", err))
		return
	}

	if len(request.Names) == 0 {
		writeGatewayStatusError(w, status.Error(codes.InvalidArgument, "names is required"))
		return
	}
	if len(request.Names) > maxUserNotificationBatchSize {
		writeGatewayStatusError(w, status.Errorf(codes.InvalidArgument, "batch size must be at most %d", maxUserNotificationBatchSize))
		return
	}
	if strings.TrimSpace(request.Status) != string(apipb.UserNotification_ARCHIVED.String()) {
		// Batch handling is the inbox's archive/clear-unread operation. Rejecting
		// UNREAD here prevents a stale or retried batch from moving handled items
		// back to the unread state.
		writeGatewayStatusError(w, status.Error(codes.InvalidArgument, "only ARCHIVED status is supported by the notification batch endpoint"))
		return
	}

	response := batchUpdateUserNotificationsResponseJSON{
		Results:        make([]batchUpdateUserNotificationResultJSON, 0, len(request.Names)),
		RequestedCount: len(request.Names),
	}
	for _, name := range request.Names {
		result := s.updateBatchUserNotification(r.Context(), strings.TrimSpace(name))
		response.Results = append(response.Results, result)
		switch result.Outcome {
		case "succeeded":
			response.SucceededCount++
		case "skipped":
			response.SkippedCount++
		default:
			response.FailedCount++
		}
	}

	_ = httphandler.JSON(w, http.StatusOK, response)
}

func (s *APIService) updateBatchUserNotification(ctx context.Context, name string) batchUpdateUserNotificationResultJSON {
	result := batchUpdateUserNotificationResultJSON{Name: name}
	if name == "" {
		result.Outcome = "skipped"
		result.Retryable = false
		result.Code = codes.InvalidArgument.String()
		result.Message = "notification name is required"
		return result
	}

	updated, err := s.UpdateUserNotification(ctx, &apipb.UpdateUserNotificationRequest{
		Notification: &apipb.UserNotification{
			Name:   name,
			Status: apipb.UserNotification_ARCHIVED,
		},
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status"}},
	})
	if err != nil {
		grpcStatus := status.Convert(err)
		result.Code = grpcStatus.Code().String()
		result.Message = grpcStatus.Message()
		switch grpcStatus.Code() {
		case codes.InvalidArgument, codes.NotFound, codes.PermissionDenied, codes.Unauthenticated:
			// The identity is malformed, gone, or no longer readable. Retrying the
			// same frozen name cannot make progress; surface it as a skipped item.
			result.Outcome = "skipped"
			result.Retryable = false
		default:
			result.Outcome = "failed"
			result.Retryable = true
		}
		return result
	}

	result.OK = true
	result.Outcome = "succeeded"
	result.Retryable = false
	result.Status = apipb.UserNotification_ARCHIVED.String()
	if updated != nil {
		notificationJSON, marshalErr := (protojson.MarshalOptions{EmitDefaultValues: true}).Marshal(updated)
		if marshalErr == nil {
			result.Notification = notificationJSON
		}
	}
	return result
}
