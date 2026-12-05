package fileserver

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/usememos/memos/core/access"
	"github.com/usememos/memos/core/exportbatch"
	"github.com/usememos/memos/core/memoexport"
	"github.com/usememos/memos/internal/httphandler"
	"github.com/usememos/memos/store"
)

const (
	memoExportBatchRoute                   = "/file/admin/export-batches"
	memoExportBatchGenerationRoute         = "/file/admin/export-batches/generations/{generationID}"
	memoExportBatchGenerationDownloadRoute = memoExportBatchGenerationRoute + "/download"

	maxExportBatchChunkSize = 1000
	maxExportBatchRequest   = 1 << 16
)

type runExportBatchRequest struct {
	Username  string `json:"username"`
	ChunkSize int    `json:"chunkSize"`
}

type runExportBatchResponse struct {
	Result *exportbatch.RunResult `json:"result"`
	Error  string                 `json:"error,omitempty"`
}

// serveMemoExportBatches returns the durable export history. The response is
// read from history records that are only written after a generation has been
// reopened and validated.
func (s *FileServerService) serveMemoExportBatches(w http.ResponseWriter, r *http.Request) error {
	if _, err := s.requireExportBatchAdmin(r); err != nil {
		return err
	}
	if s.ExportBatch == nil {
		return &httphandler.Error{Code: http.StatusNotFound, Message: http.StatusText(http.StatusNotFound)}
	}
	return httphandler.JSON(w, http.StatusOK, map[string]any{
		"generations": s.ExportBatch.ListGenerations(),
		"runs":        s.ExportBatch.ListRuns(),
	})
}

// serveMemoExportBatchRun starts one durable batch invocation for the named
// user. A failed generation is part of the returned run history rather than a
// streamed/truncated download: the runner records interruption and keeps the
// unacknowledged items for the next run.
func (s *FileServerService) serveMemoExportBatchRun(w http.ResponseWriter, r *http.Request) error {
	caller, err := s.requireExportBatchAdmin(r)
	if err != nil {
		return err
	}
	if s.ExportBatch == nil {
		return &httphandler.Error{Code: http.StatusNotFound, Message: http.StatusText(http.StatusNotFound)}
	}

	request := runExportBatchRequest{Username: caller.Username}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxExportBatchRequest))
	if err := decoder.Decode(&request); err != nil && !errors.Is(err, io.EOF) {
		return &httphandler.Error{Code: http.StatusBadRequest, Message: "invalid export batch request"}
	}
	request.Username = strings.TrimSpace(request.Username)
	if request.Username == "" {
		request.Username = caller.Username
	}
	if request.ChunkSize < 0 || request.ChunkSize > maxExportBatchChunkSize {
		return &httphandler.Error{Code: http.StatusBadRequest, Message: "chunkSize must be between 1 and 1000"}
	}

	result, runErr := s.ExportBatch.Run(r.Context(), exportbatch.RunOptions{
		Username:  request.Username,
		ChunkSize: request.ChunkSize,
	})
	if result == nil {
		if runErr != nil {
			return &httphandler.Error{Code: http.StatusInternalServerError, Message: "failed to start export batch", Cause: runErr}
		}
		return &httphandler.Error{Code: http.StatusInternalServerError, Message: "export batch returned no result"}
	}
	response := runExportBatchResponse{Result: result}
	if runErr != nil {
		response.Error = runErr.Error()
	}
	return httphandler.JSON(w, http.StatusOK, response)
}

// serveMemoExportBatchInspection reopens one published generation and returns
// the actual memo/content/attachment file list. Manifest counts are reported
// separately and never replace the counts observed in the ZIP.
func (s *FileServerService) serveMemoExportBatchInspection(w http.ResponseWriter, r *http.Request) error {
	if _, err := s.requireExportBatchAdmin(r); err != nil {
		return err
	}
	if s.ExportBatch == nil {
		return &httphandler.Error{Code: http.StatusNotFound, Message: http.StatusText(http.StatusNotFound)}
	}
	generationID := r.PathValue("generationID")
	inspection, err := s.ExportBatch.InspectGeneration(generationID)
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			return &httphandler.Error{Code: http.StatusNotFound, Message: "export generation not found", Cause: err}
		}
		return &httphandler.Error{Code: http.StatusInternalServerError, Message: "failed to reopen export generation", Cause: err}
	}
	return httphandler.JSON(w, http.StatusOK, inspection)
}

// serveMemoExportBatchDownload serves only a succeeded, validated generation
// from the atomic archives directory. Temporary and quarantine paths have no
// route to a download.
func (s *FileServerService) serveMemoExportBatchDownload(w http.ResponseWriter, r *http.Request) error {
	if _, err := s.requireExportBatchAdmin(r); err != nil {
		return err
	}
	if s.ExportBatch == nil {
		return &httphandler.Error{Code: http.StatusNotFound, Message: http.StatusText(http.StatusNotFound)}
	}
	generationID := r.PathValue("generationID")
	path, generation, err := s.ExportBatch.GenerationPath(generationID)
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			return &httphandler.Error{Code: http.StatusNotFound, Message: "export generation not found", Cause: err}
		}
		return &httphandler.Error{Code: http.StatusConflict, Message: "export generation is not a complete archive", Cause: err}
	}
	setSecurityHeaders(w)
	w.Header().Set("Cache-Control", privateAttachmentCacheControl)
	w.Header().Set("Content-Type", memoexport.MediaType)
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": memoExportFilename(generation.Username, generation.StartedAt)}))
	http.ServeFile(w, r, path)
	return nil
}

func (s *FileServerService) requireExportBatchAdmin(r *http.Request) (*store.User, error) {
	caller, err := s.getCurrentUser(r.Context(), r)
	if err != nil {
		return nil, &httphandler.Error{Code: http.StatusInternalServerError, Message: "failed to get current user", Cause: err}
	}
	if caller == nil {
		return nil, &httphandler.Error{Code: http.StatusUnauthorized, Message: "unauthorized access"}
	}
	if !access.IsInstanceAdmin(caller) {
		return nil, &httphandler.Error{Code: http.StatusForbidden, Message: "forbidden access"}
	}
	return caller, nil
}
