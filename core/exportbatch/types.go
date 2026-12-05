// Package exportbatch owns durable, resumable generations of Memos export
// archives.
//
// A batch is split into complete generations. A generation is published only
// after its temporary ZIP has been closed and reopened by memoexport. Any
// failure leaves an interrupted record and quarantines the partial container;
// item keys from that generation are not acknowledged and therefore remain in
// the next export's real remaining set.
package exportbatch

import (
	"context"
	"io"
	"time"

	"github.com/usememos/memos/core/memoexport"
)

const (
	// HistoryFile is the atomic JSON index of runs, generations, and queues.
	HistoryFile = "history.json"
	// ArchivesDir holds only validated, atomically published ZIP files.
	ArchivesDir = "archives"
	// TempDir holds ZIP files while a generation is being written.
	TempDir = "tmp"
	// QuarantineDir holds incomplete or invalid containers that must never be
	// offered as successful exports.
	QuarantineDir = "quarantine"

	// DefaultChunkSize bounds the number of memo records in one generation.
	DefaultChunkSize = 100
)

// Status is the lifecycle state of a run or generation.
type Status string

const (
	StatusRunning     Status = "running"
	StatusSucceeded   Status = "succeeded"
	StatusInterrupted Status = "interrupted"
	StatusFailed      Status = "failed"
)

// Item is one exportable memo in a batch queue. Key is the stable Memo UID.
type Item struct {
	Key   string `json:"key"`
	Label string `json:"label,omitempty"`
}

// Generation is one complete or attempted ZIP generation.
type Generation struct {
	ID             string             `json:"id"`
	RunID          string             `json:"runId"`
	QueueID        string             `json:"queueId"`
	Username       string             `json:"username"`
	Sequence       int                `json:"sequence"`
	Status         Status             `json:"status"`
	Attempt        int                `json:"attempt"`
	StartedAt      time.Time          `json:"startedAt"`
	UpdatedAt      time.Time          `json:"updatedAt"`
	CompletedAt    *time.Time         `json:"completedAt,omitempty"`
	Items          []string           `json:"items"`
	PlannedCounts  memoexport.Counts  `json:"plannedCounts"`
	ManifestCounts *memoexport.Counts `json:"manifestCounts,omitempty"`
	ActualCounts   memoexport.Counts  `json:"actualCounts"`
	ArchiveFile    string             `json:"archiveFile,omitempty"`
	TempFile       string             `json:"tempFile,omitempty"`
	QuarantineFile string             `json:"quarantineFile,omitempty"`
	SHA256         string             `json:"sha256,omitempty"`
	Size           int64              `json:"size,omitempty"`
	Warnings       []string           `json:"warnings,omitempty"`
	Error          string             `json:"error,omitempty"`
	Recovered      bool               `json:"recovered,omitempty"`
}

// Run is one invocation of the batch runner.
type Run struct {
	ID             string     `json:"id"`
	QueueID        string     `json:"queueId"`
	Username       string     `json:"username"`
	Status         Status     `json:"status"`
	StartedAt      time.Time  `json:"startedAt"`
	UpdatedAt      time.Time  `json:"updatedAt"`
	CompletedAt    *time.Time `json:"completedAt,omitempty"`
	ChunkSize      int        `json:"chunkSize"`
	TotalItems     int        `json:"totalItems"`
	RemainingItems int        `json:"remainingItems"`
	CompletedItems int        `json:"completedItems"`
	GenerationIDs  []string   `json:"generationIds"`
	Error          string     `json:"error,omitempty"`
}

// Queue remembers item keys acknowledged by complete generations.
type Queue struct {
	ID            string    `json:"id"`
	Username      string    `json:"username"`
	CompletedKeys []string  `json:"completedKeys"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

// History is the durable management-page index.
type History struct {
	Version     int               `json:"version"`
	Generations []*Generation     `json:"generations"`
	Runs        []*Run            `json:"runs"`
	Queues      map[string]*Queue `json:"queues"`
}

// Plan is the source-specific snapshot for one batch run.
type Plan struct {
	Items  []Item
	Source any
}

// WriteRequest carries one chunk to a source exporter.
type WriteRequest struct {
	RunID      string
	Generation *Generation
	Items      []Item
	ExportTime time.Time
}

// Source adapts a Memos data source to the batch lifecycle. The adapter owns
// record conversion and must use memoexport.Writer so existing entry and
// duplicate-name validation remains in force.
type Source interface {
	Prepare(ctx context.Context, username string) (*Plan, error)
	WriteGeneration(ctx context.Context, plan any, writer *memoexport.Writer, request WriteRequest) error
}

// RunOptions controls one batch invocation.
type RunOptions struct {
	Username   string
	RunID      string
	ChunkSize  int
	ExportTime time.Time
}

// RunResult reports a run and the items still pending after it stops.
type RunResult struct {
	Run         *Run
	Generations []*Generation
	Remaining   []Item
}

// AttachmentEntry is the reopened attachment list for one memo record.
type AttachmentEntry struct {
	UID      string `json:"uid"`
	Filename string `json:"filename"`
	Path     string `json:"path,omitempty"`
	SHA256   string `json:"sha256,omitempty"`
	Size     int64  `json:"size"`
}

// FileEntry is one memo record as read back from a published archive.
type FileEntry struct {
	MemoUID     string            `json:"memoUid"`
	RecordPath  string            `json:"recordPath"`
	ContentPath string            `json:"contentPath"`
	Attachments []AttachmentEntry `json:"attachments"`
}

// Inspection is the authoritative reopened view of one generation.
type Inspection struct {
	GenerationID   string            `json:"generationId"`
	ArchiveFile    string            `json:"archiveFile"`
	ScopeUsername  string            `json:"scopeUsername,omitempty"`
	ManifestCounts memoexport.Counts `json:"manifestCounts"`
	ActualCounts   memoexport.Counts `json:"actualCounts"`
	Warnings       []string          `json:"warnings"`
	Files          []FileEntry       `json:"files"`
}

// FileFactory creates the temporary ZIP destination. Tests may wrap the file
// to inject a disk-full write failure.
type FileFactory func(path string) (io.WriteCloser, error)
