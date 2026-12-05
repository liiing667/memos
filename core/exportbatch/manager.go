package exportbatch

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pkg/errors"

	"github.com/usememos/memos/core/memoexport"
)

// Option configures a Manager.
type Option func(*Manager)

// WithFileFactory replaces the process file creator. It is intended for
// deterministic interruption tests and recovery drills.
func WithFileFactory(factory FileFactory) Option {
	return func(m *Manager) {
		if factory != nil {
			m.fileFactory = factory
		}
	}
}

// Manager durably runs export generations under one root directory.
type Manager struct {
	root        string
	source      Source
	fileFactory FileFactory

	mu      sync.Mutex
	history History
	now     func() time.Time
}

// NewManager opens (and, if needed, initializes) the batch store and recovers
// state left by a process that exited while a generation was running.
func NewManager(root string, source Source, options ...Option) (*Manager, error) {
	if strings.TrimSpace(root) == "" {
		return nil, errors.New("export batch root is required")
	}
	if source == nil {
		return nil, errors.New("export batch source is required")
	}
	absoluteRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, errors.Wrap(err, "resolve export batch root")
	}
	for _, dir := range []string{absoluteRoot, filepath.Join(absoluteRoot, ArchivesDir), filepath.Join(absoluteRoot, TempDir), filepath.Join(absoluteRoot, QuarantineDir)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, errors.Wrapf(err, "create export batch directory %s", dir)
		}
	}
	m := &Manager{
		root:        absoluteRoot,
		source:      source,
		fileFactory: defaultFileFactory,
		now:         time.Now,
		history: History{
			Version:     1,
			Generations: []*Generation{},
			Runs:        []*Run{},
			Queues:      map[string]*Queue{},
		},
	}
	for _, option := range options {
		option(m)
	}
	if err := m.loadHistory(); err != nil {
		return nil, err
	}
	if err := m.recoverLocked(); err != nil {
		return nil, err
	}
	return m, nil
}

// Root returns the managed directory.
func (m *Manager) Root() string { return m.root }

// Run executes all currently remaining items for username in complete chunks.
// A generation failure stops the run; its chunk and all later items remain
// pending because no failed generation is acknowledged.
func (m *Manager) Run(ctx context.Context, options RunOptions) (*RunResult, error) {
	username := strings.TrimSpace(options.Username)
	if username == "" {
		return nil, errors.New("username is required")
	}
	chunkSize := options.ChunkSize
	if chunkSize <= 0 {
		chunkSize = DefaultChunkSize
	}
	exportTime := options.ExportTime.UTC().Truncate(time.Second)
	if exportTime.IsZero() {
		exportTime = m.now().UTC().Truncate(time.Second)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	plan, err := m.source.Prepare(ctx, username)
	if err != nil {
		return nil, err
	}
	if plan == nil {
		return nil, errors.New("export source returned no plan")
	}
	queueID := queueIDFor(username)
	queue := m.history.Queues[queueID]
	if queue == nil {
		queue = &Queue{ID: queueID, Username: username, CompletedKeys: []string{}}
		m.history.Queues[queueID] = queue
	}
	completed := stringSet(queue.CompletedKeys)
	remaining := make([]Item, 0, len(plan.Items))
	for _, item := range plan.Items {
		if _, done := completed[item.Key]; !done {
			remaining = append(remaining, item)
		}
	}

	runID := options.RunID
	if strings.TrimSpace(runID) == "" {
		runID = m.newID("run")
	}
	now := m.now().UTC()
	run := &Run{
		ID:             runID,
		QueueID:        queueID,
		Username:       username,
		Status:         StatusRunning,
		StartedAt:      now,
		UpdatedAt:      now,
		ChunkSize:      chunkSize,
		TotalItems:     len(plan.Items),
		RemainingItems: len(remaining),
		GenerationIDs:  []string{},
	}
	m.history.Runs = append(m.history.Runs, run)
	if err := m.saveHistoryLocked(); err != nil {
		return nil, err
	}

	result := &RunResult{Run: run, Generations: []*Generation{}, Remaining: remaining}
	if len(remaining) == 0 {
		finished := m.now().UTC()
		run.Status = StatusSucceeded
		run.UpdatedAt = finished
		run.CompletedAt = &finished
		run.CompletedItems = len(plan.Items)
		result.Remaining = []Item{}
		if err := m.saveHistoryLocked(); err != nil {
			return result, err
		}
		return result, nil
	}

	for start := 0; start < len(remaining); start += chunkSize {
		if err := ctx.Err(); err != nil {
			return result, errors.Wrap(err, "export batch canceled")
		}
		end := min(start+chunkSize, len(remaining))
		chunk := remaining[start:end]
		generation, failed := m.runGenerationLocked(ctx, run, queue, plan.Source, chunk, start/chunkSize+1, exportTime)
		result.Generations = append(result.Generations, generation)
		run.GenerationIDs = append(run.GenerationIDs, generation.ID)
		if failed != nil {
			run.Status = StatusInterrupted
			run.Error = failed.Error()
			finished := m.now().UTC()
			run.UpdatedAt = finished
			run.CompletedAt = &finished
			run.CompletedItems = countCompletedPlanItems(plan.Items, queue.CompletedKeys)
			result.Remaining = pendingItems(remaining, queue.CompletedKeys)
			run.RemainingItems = len(result.Remaining)
			if err := m.saveHistoryLocked(); err != nil {
				return result, err
			}
			return result, failed
		}
	}

	finished := m.now().UTC()
	run.Status = StatusSucceeded
	run.UpdatedAt = finished
	run.CompletedAt = &finished
	run.CompletedItems = len(plan.Items)
	run.RemainingItems = 0
	result.Remaining = []Item{}
	if err := m.saveHistoryLocked(); err != nil {
		return result, err
	}
	return result, nil
}

func (m *Manager) runGenerationLocked(ctx context.Context, run *Run, queue *Queue, planSource any, chunk []Item, sequence int, exportTime time.Time) (*Generation, error) {
	now := m.now().UTC()
	generationID := m.newID("gen")
	keys := make([]string, 0, len(chunk))
	for _, item := range chunk {
		keys = append(keys, item.Key)
	}
	generation := &Generation{
		ID:        generationID,
		RunID:     run.ID,
		QueueID:   run.QueueID,
		Username:  run.Username,
		Sequence:  sequence,
		Status:    StatusRunning,
		Attempt:   1,
		StartedAt: now,
		UpdatedAt: now,
		Items:     keys,
		TempFile:  filepath.ToSlash(filepath.Join(TempDir, generationID+".zip.tmp")),
	}
	m.history.Generations = append(m.history.Generations, generation)
	if err := m.saveHistoryLocked(); err != nil {
		return generation, err
	}

	tempPath := m.relativePath(generation.TempFile)
	file, err := m.fileFactory(tempPath)
	if err != nil {
		return m.failGenerationLocked(generation, err, "create temporary archive")
	}
	writer := memoexport.NewWriter(file, exportTime)
	writeErr := m.source.WriteGeneration(ctx, planSource, writer, WriteRequest{
		RunID:      run.ID,
		Generation: generation,
		Items:      chunk,
		ExportTime: exportTime,
	})
	closeErr := error(nil)
	if writeErr == nil {
		closeErr = writer.Close()
	}
	if closeFileErr := file.Close(); closeFileErr != nil && writeErr == nil && closeErr == nil {
		closeErr = closeFileErr
	}
	if writeErr != nil {
		return m.failGenerationLocked(generation, writeErr, "write archive entries")
	}
	if closeErr != nil {
		return m.failGenerationLocked(generation, closeErr, "finalize ZIP central directory")
	}

	inspection, err := inspectArchiveFile(tempPath, generation.ID, "")
	if err != nil {
		return m.failGenerationLocked(generation, err, "reopen temporary archive")
	}
	if !sameKeys(keys, inspection.FileUIDs()) {
		err := errors.Errorf("archive file list %v does not match generation items %v", inspection.FileUIDs(), keys)
		return m.failGenerationLocked(generation, err, "verify archive file list")
	}
	stat, err := os.Stat(tempPath)
	if err != nil {
		return m.failGenerationLocked(generation, err, "stat completed archive")
	}
	digest, err := hashFile(tempPath)
	if err != nil {
		return m.failGenerationLocked(generation, err, "hash completed archive")
	}

	finalRelative := filepath.ToSlash(filepath.Join(ArchivesDir, generationID+".zip"))
	finalPath := m.relativePath(finalRelative)
	if err := os.Rename(tempPath, finalPath); err != nil {
		return m.failGenerationLocked(generation, err, "publish complete archive")
	}

	completedAt := m.now().UTC()
	generation.Status = StatusSucceeded
	generation.UpdatedAt = completedAt
	generation.CompletedAt = &completedAt
	generation.ArchiveFile = finalRelative
	generation.TempFile = ""
	generation.ActualCounts = inspection.ActualCounts
	generation.PlannedCounts = inspection.ManifestCounts
	generation.ManifestCounts = &inspection.ManifestCounts
	generation.Warnings = inspection.Warnings
	generation.SHA256 = digest
	generation.Size = stat.Size()

	completed := stringSet(queue.CompletedKeys)
	for _, key := range keys {
		if _, exists := completed[key]; !exists {
			queue.CompletedKeys = append(queue.CompletedKeys, key)
		}
		completed[key] = struct{}{}
	}
	queue.UpdatedAt = completedAt
	if err := m.saveHistoryLocked(); err != nil {
		return generation, err
	}
	return generation, nil
}

func (m *Manager) failGenerationLocked(generation *Generation, cause error, context string) (*Generation, error) {
	err := errors.Wrap(cause, context)
	now := m.now().UTC()
	generation.Status = StatusInterrupted
	generation.UpdatedAt = now
	generation.Error = err.Error()
	if generation.TempFile != "" {
		quarantineRelative, moveErr := m.quarantineTempLocked(generation.TempFile, generation.ID)
		if moveErr != nil {
			generation.Warnings = append(generation.Warnings, "could not quarantine partial archive: "+moveErr.Error())
		} else if quarantineRelative != "" {
			generation.QuarantineFile = quarantineRelative
			generation.TempFile = ""
		}
	}
	_ = m.saveHistoryLocked()
	return generation, err
}

// Remaining returns the current source items not acknowledged by a complete
// generation. It is the queue the next export should use.
func (m *Manager) Remaining(ctx context.Context, username string) ([]Item, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return nil, errors.New("username is required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	plan, err := m.source.Prepare(ctx, username)
	if err != nil {
		return nil, err
	}
	queue := m.history.Queues[queueIDFor(username)]
	completed := map[string]struct{}{}
	if queue != nil {
		completed = stringSet(queue.CompletedKeys)
	}
	remaining := make([]Item, 0, len(plan.Items))
	for _, item := range plan.Items {
		if _, ok := completed[item.Key]; !ok {
			remaining = append(remaining, item)
		}
	}
	return remaining, nil
}

// ListGenerations returns generation records newest first.
func (m *Manager) ListGenerations() []*Generation {
	m.mu.Lock()
	defer m.mu.Unlock()
	result := make([]*Generation, 0, len(m.history.Generations))
	for _, generation := range m.history.Generations {
		copied := *generation
		copied.Items = slices.Clone(generation.Items)
		copied.Warnings = slices.Clone(generation.Warnings)
		if generation.ManifestCounts != nil {
			counts := *generation.ManifestCounts
			copied.ManifestCounts = &counts
		}
		result = append(result, &copied)
	}
	slices.SortFunc(result, func(a, b *Generation) int {
		return b.StartedAt.Compare(a.StartedAt)
	})
	return result
}

// ListRuns returns run records newest first.
func (m *Manager) ListRuns() []*Run {
	m.mu.Lock()
	defer m.mu.Unlock()
	result := make([]*Run, 0, len(m.history.Runs))
	for _, run := range m.history.Runs {
		copied := *run
		copied.GenerationIDs = slices.Clone(run.GenerationIDs)
		result = append(result, &copied)
	}
	slices.SortFunc(result, func(a, b *Run) int { return b.StartedAt.Compare(a.StartedAt) })
	return result
}

// GetGeneration returns one copied generation record.
func (m *Manager) GetGeneration(id string) (*Generation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, generation := range m.history.Generations {
		if generation.ID == id {
			copied := *generation
			copied.Items = slices.Clone(generation.Items)
			copied.Warnings = slices.Clone(generation.Warnings)
			return &copied, nil
		}
	}
	return nil, errors.Errorf("export generation %q not found", id)
}

// LatestSuccessful returns the newest validated published generation.
func (m *Manager) LatestSuccessful() (*Generation, error) {
	for _, generation := range m.ListGenerations() {
		if generation.Status == StatusSucceeded && generation.ArchiveFile != "" {
			return generation, nil
		}
	}
	return nil, errors.New("no successful export generation")
}

// InspectGeneration reopens a published generation and returns its actual
// memo/content/attachment file list.
func (m *Manager) InspectGeneration(id string) (*Inspection, error) {
	generation, err := m.GetGeneration(id)
	if err != nil {
		return nil, err
	}
	if generation.Status != StatusSucceeded || generation.ArchiveFile == "" {
		return nil, errors.Errorf("generation %s is not a complete published archive", id)
	}
	path := m.relativePath(generation.ArchiveFile)
	return inspectArchiveFile(path, generation.ID, generation.ArchiveFile)
}

// GenerationPath resolves a successful generation's absolute archive path.
func (m *Manager) GenerationPath(id string) (string, *Generation, error) {
	generation, err := m.GetGeneration(id)
	if err != nil {
		return "", nil, err
	}
	if generation.Status != StatusSucceeded || generation.ArchiveFile == "" {
		return "", nil, errors.Errorf("generation %s has no complete archive", id)
	}
	path := m.relativePath(generation.ArchiveFile)
	if _, err := os.Stat(path); err != nil {
		return "", nil, errors.Wrap(err, "published archive is missing")
	}
	return path, generation, nil
}

func (m *Manager) loadHistory() error {
	data, err := os.ReadFile(filepath.Join(m.root, HistoryFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return errors.Wrap(err, "read export history")
	}
	if err := json.Unmarshal(data, &m.history); err != nil {
		return errors.Wrap(err, "parse export history")
	}
	if m.history.Queues == nil {
		m.history.Queues = map[string]*Queue{}
	}
	if m.history.Generations == nil {
		m.history.Generations = []*Generation{}
	}
	if m.history.Runs == nil {
		m.history.Runs = []*Run{}
	}
	return nil
}

func (m *Manager) saveHistoryLocked() error {
	m.history.Version = 1
	data, err := json.MarshalIndent(&m.history, "", "  ")
	if err != nil {
		return errors.Wrap(err, "encode export history")
	}
	tmpPath := filepath.Join(m.root, HistoryFile+".tmp")
	if err := os.WriteFile(tmpPath, data, 0o600); err != nil {
		return errors.Wrap(err, "write export history temporary file")
	}
	if err := os.Rename(tmpPath, filepath.Join(m.root, HistoryFile)); err != nil {
		return errors.Wrap(err, "publish export history")
	}
	return nil
}

func (m *Manager) recoverLocked() error {
	changed := false
	for _, run := range m.history.Runs {
		if run.Status == StatusRunning {
			run.Status = StatusInterrupted
			run.Error = "process exited before the batch run completed"
			finished := m.now().UTC()
			run.UpdatedAt = finished
			run.CompletedAt = &finished
			changed = true
		}
	}
	for _, generation := range m.history.Generations {
		if generation.Status != StatusRunning {
			continue
		}
		generation.Status = StatusInterrupted
		generation.Recovered = true
		generation.Error = "process exited before the ZIP central directory was finalized"
		generation.UpdatedAt = m.now().UTC()
		if generation.TempFile != "" {
			if _, err := m.quarantineTempLocked(generation.TempFile, generation.ID); err != nil {
				return err
			}
			generation.TempFile = ""
		}
		changed = true
	}
	if err := m.recoverOrphansLocked(); err != nil {
		return err
	}
	if changed {
		return m.saveHistoryLocked()
	}
	return nil
}

func (m *Manager) recoverOrphansLocked() error {
	tempEntries, err := os.ReadDir(filepath.Join(m.root, TempDir))
	if err != nil {
		return errors.Wrap(err, "read temporary export directory")
	}
	for _, entry := range tempEntries {
		if entry.IsDir() {
			continue
		}
		relative := filepath.ToSlash(filepath.Join(TempDir, entry.Name()))
		quarantineRelative, err := m.quarantineTempLocked(relative, "orphan-"+strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name())))
		if err != nil {
			return err
		}
		_ = quarantineRelative
	}
	archiveEntries, err := os.ReadDir(filepath.Join(m.root, ArchivesDir))
	if err != nil {
		return errors.Wrap(err, "read published export directory")
	}
	known := map[string]struct{}{}
	for _, generation := range m.history.Generations {
		if generation.ArchiveFile != "" {
			known[generation.ArchiveFile] = struct{}{}
		}
	}
	for _, entry := range archiveEntries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".zip" {
			continue
		}
		relative := filepath.ToSlash(filepath.Join(ArchivesDir, entry.Name()))
		if _, ok := known[relative]; ok {
			continue
		}
		path := m.relativePath(relative)
		inspection, inspectErr := inspectArchiveFile(path, strings.TrimSuffix(entry.Name(), ".zip"), relative)
		now := m.now().UTC()
		generation := &Generation{
			ID:          strings.TrimSuffix(entry.Name(), ".zip"),
			QueueID:     "recovered",
			Status:      StatusInterrupted,
			StartedAt:   now,
			UpdatedAt:   now,
			ArchiveFile: relative,
			Error:       "unindexed archive could not be reopened as a complete generation",
			Recovered:   true,
		}
		if inspectErr == nil {
			stat, _ := os.Stat(path)
			digest, _ := hashFile(path)
			generation.Status = StatusSucceeded
			generation.Error = ""
			generation.CompletedAt = &now
			generation.ActualCounts = inspection.ActualCounts
			generation.PlannedCounts = inspection.ManifestCounts
			generation.ManifestCounts = &inspection.ManifestCounts
			generation.Warnings = inspection.Warnings
			generation.SHA256 = digest
			if stat != nil {
				generation.Size = stat.Size()
			}
			if inspection.ScopeUsername != "" {
				generation.Username = inspection.ScopeUsername
				generation.QueueID = queueIDFor(generation.Username)
			}
		} else {
			quarantineRelative, moveErr := m.quarantineArchiveLocked(relative, generation.ID)
			if moveErr != nil {
				return moveErr
			}
			generation.ArchiveFile = ""
			generation.QuarantineFile = quarantineRelative
			generation.Error = inspectErr.Error()
		}
		m.history.Generations = append(m.history.Generations, generation)
	}
	return m.saveHistoryLocked()
}

func (m *Manager) quarantineTempLocked(relativeTemp, id string) (string, error) {
	return m.quarantinePathLocked(relativeTemp, filepath.ToSlash(filepath.Join(QuarantineDir, id+".partial.zip")))
}

func (m *Manager) quarantineArchiveLocked(relativeArchive, id string) (string, error) {
	return m.quarantinePathLocked(relativeArchive, filepath.ToSlash(filepath.Join(QuarantineDir, id+".invalid.zip")))
}

func (m *Manager) quarantinePathLocked(sourceRelative, destinationRelative string) (string, error) {
	source := m.relativePath(sourceRelative)
	if _, err := os.Stat(source); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", errors.Wrap(err, "stat partial archive")
	}
	destination := m.relativePath(destinationRelative)
	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		return "", errors.Wrap(err, "create quarantine directory")
	}
	if err := os.Rename(source, destination); err != nil {
		if removeErr := os.Remove(source); removeErr == nil {
			return "", nil
		}
		return "", errors.Wrap(err, "quarantine partial archive")
	}
	return destinationRelative, nil
}

func (m *Manager) relativePath(relative string) string {
	return filepath.Join(m.root, filepath.FromSlash(strings.TrimPrefix(relative, "/")))
}

func (m *Manager) newID(prefix string) string {
	var random [6]byte
	if _, err := rand.Read(random[:]); err != nil {
		return fmt.Sprintf("%s-%d", prefix, m.now().UnixNano())
	}
	return fmt.Sprintf("%s-%s-%x", prefix, m.now().UTC().Format("20060102T150405Z"), random)
}

func defaultFileFactory(path string) (io.WriteCloser, error) {
	return os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
}

func queueIDFor(username string) string { return "user:" + username }

func stringSet(values []string) map[string]struct{} {
	result := make(map[string]struct{}, len(values))
	for _, value := range values {
		result[value] = struct{}{}
	}
	return result
}

func sameKeys(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	aSet := stringSet(a)
	for _, value := range b {
		if _, ok := aSet[value]; !ok {
			return false
		}
	}
	return true
}

func countCompletedPlanItems(items []Item, completed []string) int {
	completedSet := stringSet(completed)
	count := 0
	for _, item := range items {
		if _, ok := completedSet[item.Key]; ok {
			count++
		}
	}
	return count
}

func pendingItems(all []Item, completed []string) []Item {
	completedSet := stringSet(completed)
	result := make([]Item, 0, len(all))
	for _, item := range all {
		if _, ok := completedSet[item.Key]; !ok {
			result = append(result, item)
		}
	}
	return result
}

func hashFile(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", errors.Wrap(err, "open archive for checksum")
	}
	defer file.Close()
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return "", errors.Wrap(err, "hash archive")
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}
