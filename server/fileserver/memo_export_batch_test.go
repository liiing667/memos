package fileserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/usememos/memos/core/exportbatch"
	"github.com/usememos/memos/core/memoexport"
	"github.com/usememos/memos/internal/httphandler"
	"github.com/usememos/memos/internal/profile"
	"github.com/usememos/memos/markdown"
	apipb "github.com/usememos/memos/proto/gen/api"
	"github.com/usememos/memos/server/api"
	"github.com/usememos/memos/server/auth"
	"github.com/usememos/memos/store"
	"github.com/usememos/memos/store/db"
)

type batchFixture struct {
	ctx     context.Context
	t       *testing.T
	svc     *api.APIService
	fs      *FileServerService
	stores  *store.Store
	mux     *http.ServeMux
	admin   *store.User
	member  *store.User
	target  *store.User
	secret  string
	cleanup func()
}

func newMemoExportBatchFixture(t *testing.T) *batchFixture {
	t.Helper()
	ctx := context.Background()
	dataDir := t.TempDir()
	profileValue := &profile.Profile{
		Demo:    true,
		Version: "test-1.0.0",
		Driver:  "sqlite",
		Data:    dataDir,
		DSN:     filepath.Join(dataDir, "batch-test.db"),
	}
	driver, err := db.NewDBDriver(profileValue)
	require.NoError(t, err)
	stores := store.New(driver, profileValue)
	require.NoError(t, stores.Migrate(ctx))

	secret := "batch-test-secret"
	svc := &api.APIService{
		Secret:          secret,
		Profile:         profileValue,
		Store:           stores,
		MarkdownService: markdown.NewService(markdown.WithTagExtension()),
		SSEHub:          api.NewSSEHub(),
	}
	fileServer := NewFileServerService(profileValue, stores, secret)
	mux := http.NewServeMux()
	fileServer.RegisterRoutes(mux, http.HandlerFunc(httphandler.NotFound))

	admin, err := stores.CreateUser(ctx, &store.User{Username: "batch-admin", Role: store.RoleAdmin, Email: "batch-admin@example.com"})
	require.NoError(t, err)
	member, err := stores.CreateUser(ctx, &store.User{Username: "batch-member", Role: store.RoleUser, Email: "batch-member@example.com"})
	require.NoError(t, err)
	target, err := stores.CreateUser(ctx, &store.User{Username: "batch-target", Role: store.RoleUser, Email: "batch-target@example.com"})
	require.NoError(t, err)

	targetCtx := context.WithValue(ctx, auth.UserIDContextKey, target.ID)
	for _, memoUID := range []string{"batch-memo-1", "batch-memo-2"} {
		_, err := svc.CreateMemo(targetCtx, &apipb.CreateMemoRequest{
			MemoId: memoUID,
			Memo: &apipb.Memo{
				Content:    "batch recovery note " + memoUID,
				Visibility: apipb.Visibility_PRIVATE,
			},
		})
		require.NoError(t, err)
	}

	return &batchFixture{
		ctx: ctx, t: t, svc: svc, fs: fileServer, stores: stores, mux: mux,
		admin: admin, member: member, target: target, secret: secret,
		cleanup: func() { _ = stores.Close() },
	}
}

func (f *batchFixture) request(method, path string, as *store.User, body any) *httptest.ResponseRecorder {
	f.t.Helper()
	var reader io.Reader
	if body != nil {
		payload, err := json.Marshal(body)
		require.NoError(f.t, err)
		reader = bytes.NewReader(payload)
	}
	req := httptest.NewRequest(method, path, reader)
	if as != nil {
		req.AddCookie(newRefreshTokenCookie(f.ctx, f.t, f.stores, as.ID, f.secret))
	}
	recorder := httptest.NewRecorder()
	f.mux.ServeHTTP(recorder, req)
	return recorder
}

func decodeBatchResponse[T any](t *testing.T, recorder *httptest.ResponseRecorder) T {
	t.Helper()
	var value T
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &value))
	return value
}

type batchHTTPRunResponse struct {
	Result *exportbatch.RunResult `json:"result"`
	Error  string                 `json:"error,omitempty"`
}

type batchHTTPHistoryResponse struct {
	Generations []*exportbatch.Generation `json:"generations"`
	Runs        []*exportbatch.Run        `json:"runs"`
}

func batchGenerationPath(id string) string {
	return "/file/admin/export-batches/generations/" + id
}

func batchDownloadPath(id string) string {
	return batchGenerationPath(id) + "/download"
}

func TestWriteMemoExportOrdinaryFullArchivePathUnchanged(t *testing.T) {
	f := newMemoExportBatchFixture(t)
	defer f.cleanup()

	var buffer bytes.Buffer
	exportTime := time.Date(2026, 12, 6, 16, 30, 0, 0, time.UTC)
	require.NoError(t, f.svc.WriteMemoExport(f.ctx, f.target, &buffer, exportTime))
	archive, err := memoexport.Read(bytes.NewReader(buffer.Bytes()), int64(buffer.Len()))
	require.NoError(t, err)
	require.Equal(t, "batch-target", archive.Manifest.Scope.User.Username)
	require.Equal(t, &memoexport.Counts{Memos: 2, Attachments: 0}, archive.Manifest.Counts)
	require.Equal(t, archive.ActualCounts, memoexport.Counts{Memos: 2})
	require.Len(t, archive.Memos, 2)
}

func TestServeMemoExportBatchRunHistoryInspectAndDownload(t *testing.T) {
	f := newMemoExportBatchFixture(t)
	defer f.cleanup()

	manager, err := exportbatch.NewManager(filepath.Join(t.TempDir(), "export-batches"), api.NewMemoExportBatchSource(f.svc))
	require.NoError(t, err)
	f.fs.ExportBatch = manager

	runRecorder := f.request(http.MethodPost, "/file/admin/export-batches", f.admin, map[string]any{
		"username":  f.target.Username,
		"chunkSize": 1,
	})
	require.Equal(t, http.StatusOK, runRecorder.Code, runRecorder.Body.String())
	runResponse := decodeBatchResponse[batchHTTPRunResponse](t, runRecorder)
	require.NotNil(t, runResponse.Result)
	require.Equal(t, exportbatch.StatusSucceeded, runResponse.Result.Run.Status, runResponse.Error)
	require.Len(t, runResponse.Result.Generations, 2)
	for _, generation := range runResponse.Result.Generations {
		require.Equal(t, exportbatch.StatusSucceeded, generation.Status)
		require.Equal(t, 1, generation.ActualCounts.Memos)
		require.FileExists(t, filepath.Join(manager.Root(), generation.ArchiveFile))
	}

	historyRecorder := f.request(http.MethodGet, "/file/admin/export-batches", f.admin, nil)
	require.Equal(t, http.StatusOK, historyRecorder.Code)
	history := decodeBatchResponse[batchHTTPHistoryResponse](t, historyRecorder)
	require.Len(t, history.Generations, 2)

	firstID := runResponse.Result.Generations[0].ID
	inspectionRecorder := f.request(http.MethodGet, batchGenerationPath(firstID), f.admin, nil)
	require.Equal(t, http.StatusOK, inspectionRecorder.Code)
	inspection := decodeBatchResponse[exportbatch.Inspection](t, inspectionRecorder)
	require.Len(t, inspection.Files, 1)
	require.Contains(t, []string{"batch-memo-1", "batch-memo-2"}, inspection.Files[0].MemoUID)
	require.Equal(t, 1, inspection.ActualCounts.Memos)

	downloadRecorder := f.request(http.MethodGet, batchDownloadPath(firstID), f.admin, nil)
	require.Equal(t, http.StatusOK, downloadRecorder.Code)
	require.Equal(t, memoexport.MediaType, downloadRecorder.Header().Get("Content-Type"))
	archive, err := memoexport.Read(bytes.NewReader(downloadRecorder.Body.Bytes()), int64(downloadRecorder.Body.Len()))
	require.NoError(t, err)
	require.Len(t, archive.Memos, 1)

	require.Equal(t, http.StatusForbidden, f.request(http.MethodGet, "/file/admin/export-batches", f.member, nil).Code)
	require.Equal(t, http.StatusUnauthorized, f.request(http.MethodGet, "/file/admin/export-batches", nil, nil).Code)
	require.Equal(t, http.StatusForbidden, f.request(http.MethodPost, "/file/admin/export-batches", f.member, map[string]any{}).Code)
}

var errBatchDiskFull = errors.New("simulated ENOSPC: no space left on device")

type batchCapacityWriter struct {
	file      *os.File
	remaining int64
}

func (w *batchCapacityWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if w.remaining <= 0 {
		return 0, errBatchDiskFull
	}
	if int64(len(p)) > w.remaining {
		n, err := w.file.Write(p[:w.remaining])
		w.remaining -= int64(n)
		if err != nil {
			return n, err
		}
		return n, errBatchDiskFull
	}
	n, err := w.file.Write(p)
	w.remaining -= int64(n)
	return n, err
}

func (w *batchCapacityWriter) Close() error { return w.file.Close() }

type batchFaultFactory struct {
	calls      int
	failOnCall int
	capacity   int64
}

func (f *batchFaultFactory) create(path string) (io.WriteCloser, error) {
	f.calls++
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	if f.calls == f.failOnCall {
		return &batchCapacityWriter{file: file, remaining: f.capacity}, nil
	}
	return file, nil
}

func TestServeMemoExportBatchInterruptionRecoveryPreservesRemaining(t *testing.T) {
	f := newMemoExportBatchFixture(t)
	defer f.cleanup()
	root := filepath.Join(t.TempDir(), "export-batches")
	faults := &batchFaultFactory{failOnCall: 2, capacity: 256}
	interruptedManager, err := exportbatch.NewManager(
		root,
		api.NewMemoExportBatchSource(f.svc),
		exportbatch.WithFileFactory(faults.create),
	)
	require.NoError(t, err)
	f.fs.ExportBatch = interruptedManager

	interruptedRecorder := f.request(http.MethodPost, "/file/admin/export-batches", f.admin, map[string]any{
		"username":  f.target.Username,
		"chunkSize": 1,
	})
	require.Equal(t, http.StatusOK, interruptedRecorder.Code, interruptedRecorder.Body.String())
	interruptedResponse := decodeBatchResponse[batchHTTPRunResponse](t, interruptedRecorder)
	require.NotNil(t, interruptedResponse.Result)
	require.Equal(t, exportbatch.StatusInterrupted, interruptedResponse.Result.Run.Status)
	require.Contains(t, interruptedResponse.Error, "simulated ENOSPC")
	require.Len(t, interruptedResponse.Result.Generations, 2)
	completeGeneration := interruptedResponse.Result.Generations[0]
	interruptedGeneration := interruptedResponse.Result.Generations[1]
	require.Equal(t, exportbatch.StatusSucceeded, completeGeneration.Status)
	require.Equal(t, exportbatch.StatusInterrupted, interruptedGeneration.Status)
	require.Empty(t, interruptedGeneration.ArchiveFile)
	require.NotEmpty(t, interruptedGeneration.QuarantineFile)

	// A partial generation has no download route.
	partialDownload := f.request(http.MethodGet, batchDownloadPath(interruptedGeneration.ID), f.admin, nil)
	require.Equal(t, http.StatusConflict, partialDownload.Code)

	quarantined, err := filepath.Glob(filepath.Join(root, exportbatch.QuarantineDir, "*.partial.zip"))
	require.NoError(t, err)
	require.Len(t, quarantined, 1)
	published, err := filepath.Glob(filepath.Join(root, exportbatch.ArchivesDir, "*.zip"))
	require.NoError(t, err)
	require.Len(t, published, 1)

	// Restart with the disk condition cleared. A new manager recovers history;
	// the interrupted chunk's key was never acknowledged.
	recoveryManager, err := exportbatch.NewManager(root, api.NewMemoExportBatchSource(f.svc))
	require.NoError(t, err)
	f.fs.ExportBatch = recoveryManager
	recoveryRecorder := f.request(http.MethodPost, "/file/admin/export-batches", f.admin, map[string]any{
		"username":  f.target.Username,
		"chunkSize": 1,
	})
	require.Equal(t, http.StatusOK, recoveryRecorder.Code, recoveryRecorder.Body.String())
	recoveryResponse := decodeBatchResponse[batchHTTPRunResponse](t, recoveryRecorder)
	require.NotNil(t, recoveryResponse.Result)
	require.Equal(t, exportbatch.StatusSucceeded, recoveryResponse.Result.Run.Status, recoveryResponse.Error)
	require.Len(t, recoveryResponse.Result.Generations, 1)
	require.Equal(t, 1, recoveryResponse.Result.Generations[0].ActualCounts.Memos)

	historyRecorder := f.request(http.MethodGet, "/file/admin/export-batches", f.admin, nil)
	require.Equal(t, http.StatusOK, historyRecorder.Code)
	history := decodeBatchResponse[batchHTTPHistoryResponse](t, historyRecorder)

	reopenedUIDs := map[string]int{}
	successfulGenerations := 0
	for _, generation := range history.Generations {
		if generation.Status != exportbatch.StatusSucceeded {
			continue
		}
		successfulGenerations++
		inspection, err := recoveryManager.InspectGeneration(generation.ID)
		require.NoError(t, err)
		for _, file := range inspection.Files {
			reopenedUIDs[file.MemoUID]++
		}
		path, _, err := recoveryManager.GenerationPath(generation.ID)
		require.NoError(t, err)
		archiveFile, err := os.Open(path)
		require.NoError(t, err)
		stat, err := archiveFile.Stat()
		require.NoError(t, err)
		archive, err := memoexport.Read(archiveFile, stat.Size())
		require.NoError(t, err)
		require.NoError(t, archiveFile.Close())
		require.Len(t, archive.Memos, generation.ActualCounts.Memos)
	}
	require.Equal(t, 2, successfulGenerations)
	require.Equal(t, map[string]int{"batch-memo-1": 1, "batch-memo-2": 1}, reopenedUIDs)

	publishedAfterRecovery, err := filepath.Glob(filepath.Join(root, exportbatch.ArchivesDir, "*.zip"))
	require.NoError(t, err)
	require.Len(t, publishedAfterRecovery, 2)
}
