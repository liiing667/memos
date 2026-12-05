package exportbatch_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/usememos/memos/core/exportbatch"
	"github.com/usememos/memos/core/memoexport"
)

type drillAttachment struct {
	UID      string
	Filename string
	Content  []byte
}

type drillMemo struct {
	UID         string
	Content     string
	Attachments []drillAttachment
}

type drillSource struct {
	username string
	memos    map[string]drillMemo
	order    []string
}

func newDrillSource(username string, memos []drillMemo) *drillSource {
	source := &drillSource{username: username, memos: make(map[string]drillMemo, len(memos)), order: make([]string, 0, len(memos))}
	for _, memo := range memos {
		source.memos[memo.UID] = memo
		source.order = append(source.order, memo.UID)
	}
	return source
}

func (s *drillSource) Prepare(_ context.Context, username string) (*exportbatch.Plan, error) {
	if username != s.username {
		return nil, errors.New("unexpected username " + username)
	}
	items := make([]exportbatch.Item, 0, len(s.order))
	for _, uid := range s.order {
		items = append(items, exportbatch.Item{Key: uid, Label: uid})
	}
	return &exportbatch.Plan{Items: items, Source: s}, nil
}

func (s *drillSource) WriteGeneration(_ context.Context, plan any, writer *memoexport.Writer, request exportbatch.WriteRequest) error {
	source, ok := plan.(*drillSource)
	if !ok {
		return errors.New("unexpected drill plan")
	}
	exportTime := request.ExportTime
	var memoCount, attachmentCount int
	for _, item := range request.Items {
		memo := source.memos[item.Key]
		memoCount++
		attachmentCount += len(memo.Attachments)
	}
	if err := writer.WriteManifest(&memoexport.Manifest{
		Generator:  memoexport.Generator{Name: "memos-recovery-drill", Version: "test"},
		ExportTime: memoexport.FormatTime(exportTime.Unix()),
		Scope: memoexport.Scope{
			Kind: memoexport.ScopeKindUser,
			User: &memoexport.ScopeUser{Username: source.username, DisplayName: "Nightly Export Admin"},
		},
		Counts: &memoexport.Counts{Memos: memoCount, Attachments: attachmentCount},
	}); err != nil {
		return err
	}
	for _, item := range request.Items {
		memo := source.memos[item.Key]
		index, err := strconv.Atoi(strings.TrimPrefix(memo.UID, "memo-"))
		if err != nil {
			return err
		}
		createTime := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(index) * time.Hour)
		record := &memoexport.Memo{
			UID:         memo.UID,
			Creator:     source.username,
			CreateTime:  memoexport.FormatTime(createTime.Unix()),
			UpdateTime:  memoexport.FormatTime(createTime.Unix()),
			State:       "NORMAL",
			Visibility:  "PRIVATE",
			ContentPath: memoexport.ContentPath(memo.UID),
		}
		for _, attachment := range memo.Attachments {
			path := memoexport.AttachmentPath(attachment.UID, attachment.Filename)
			digest, size, err := writer.WriteAttachment(path, bytes.NewReader(attachment.Content))
			if err != nil {
				return err
			}
			record.Attachments = append(record.Attachments, memoexport.Attachment{
				UID:        attachment.UID,
				Filename:   attachment.Filename,
				Type:       "application/octet-stream",
				Size:       size,
				SHA256:     digest,
				Path:       path,
				CreateTime: memoexport.FormatTime(createTime.Unix()),
			})
		}
		if err := writer.WriteMemo(record, []byte(memo.Content)); err != nil {
			return err
		}
	}
	return nil
}

var errInjectedDiskFull = errors.New("simulated ENOSPC: no space left on device")

// diskCapacityWriter behaves like a filesystem whose remaining capacity is
// exhausted: it accepts only the bytes that fit and reports ENOSPC for the
// remainder, leaving a truncated container.
type diskCapacityWriter struct {
	file      *os.File
	remaining int64
}

func (w *diskCapacityWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if w.remaining <= 0 {
		return 0, errInjectedDiskFull
	}
	if int64(len(p)) > w.remaining {
		n, err := w.file.Write(p[:w.remaining])
		w.remaining -= int64(n)
		if err != nil {
			return n, err
		}
		return n, errInjectedDiskFull
	}
	n, err := w.file.Write(p)
	w.remaining -= int64(n)
	return n, err
}

func (w *diskCapacityWriter) Close() error { return w.file.Close() }

type faultFileFactory struct {
	createCount    int
	failOnCreate   int
	failAfterBytes int
}

func (f *faultFileFactory) create(path string) (io.WriteCloser, error) {
	f.createCount++
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	if f.createCount == f.failOnCreate {
		return &diskCapacityWriter{file: file, remaining: int64(f.failAfterBytes)}, nil
	}
	return file, nil
}

func TestExportBatchInterruptionAndRecoveryDrill(t *testing.T) {
	ctx := context.Background()
	artifactDir := os.Getenv("EXPORT_RECOVERY_ARTIFACT_DIR")
	root := os.Getenv("EXPORT_RECOVERY_ROOT")
	if root == "" {
		root = filepath.Join(t.TempDir(), "export-batches")
	}
	if artifactDir != "" {
		if err := os.MkdirAll(artifactDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(root, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	memos := []drillMemo{
		{UID: "memo-001", Content: "nightly note one", Attachments: []drillAttachment{{UID: "att-dup-a", Filename: "same-name.txt", Content: bytes.Repeat([]byte("same filename, first UID\n"), 20)}}},
		{UID: "memo-002", Content: "nightly note two"},
		{UID: "memo-003", Content: "nightly note three"},
		{UID: "memo-004", Content: "interrupted note four", Attachments: []drillAttachment{{UID: "att-dup-b", Filename: "same-name.txt", Content: bytes.Repeat([]byte("same filename, second UID with more bytes\n"), 30)}}},
		{UID: "memo-005", Content: "interrupted note five", Attachments: []drillAttachment{{UID: "att-big-5", Filename: "payload-5.bin", Content: bytes.Repeat([]byte("5"), 4096)}}},
		{UID: "memo-006", Content: "interrupted note six", Attachments: []drillAttachment{{UID: "att-big-6", Filename: "payload-6.bin", Content: bytes.Repeat([]byte("6"), 4096)}}},
		{UID: "memo-007", Content: "recovery note seven"},
		{UID: "memo-008", Content: "recovery note eight"},
	}
	source := newDrillSource("nightly-admin", memos)
	faults := &faultFileFactory{failOnCreate: 2, failAfterBytes: 512}
	interruptedManager, err := exportbatch.NewManager(root, source, exportbatch.WithFileFactory(faults.create))
	if err != nil {
		t.Fatal(err)
	}

	fixedTime := time.Date(2026, 12, 6, 16, 30, 0, 0, time.UTC)
	first, runErr := interruptedManager.Run(ctx, exportbatch.RunOptions{
		Username:   "nightly-admin",
		RunID:      "drill-interrupted-run",
		ChunkSize:  3,
		ExportTime: fixedTime,
	})
	if !errors.Is(runErr, errInjectedDiskFull) {
		t.Fatalf("expected injected disk-full error, got %v", runErr)
	}
	if first.Run.Status != exportbatch.StatusInterrupted {
		t.Fatalf("run status = %s, want interrupted", first.Run.Status)
	}
	if len(first.Generations) != 2 {
		t.Fatalf("generations = %d, want 2", len(first.Generations))
	}
	completedGen := first.Generations[0]
	interruptedGen := first.Generations[1]
	if completedGen.Status != exportbatch.StatusSucceeded || completedGen.ActualCounts.Memos != 3 {
		t.Fatalf("first generation not complete: %+v", completedGen)
	}
	if interruptedGen.Status != exportbatch.StatusInterrupted || interruptedGen.ArchiveFile != "" {
		t.Fatalf("second generation must be interrupted and unpublished: %+v", interruptedGen)
	}
	if interruptedGen.QuarantineFile == "" {
		t.Fatal("partial archive was not quarantined")
	}

	remainingAfterInterruption, err := interruptedManager.Remaining(ctx, "nightly-admin")
	if err != nil {
		t.Fatal(err)
	}
	if got := itemKeys(remainingAfterInterruption); strings.Join(got, ",") != "memo-004,memo-005,memo-006,memo-007,memo-008" {
		t.Fatalf("remaining = %v", got)
	}

	archives, err := filepath.Glob(filepath.Join(root, exportbatch.ArchivesDir, "*.zip"))
	if err != nil {
		t.Fatal(err)
	}
	if len(archives) != 1 {
		t.Fatalf("published archives after interruption = %v, want exactly one complete generation", archives)
	}
	quarantined, err := filepath.Glob(filepath.Join(root, exportbatch.QuarantineDir, "*.partial.zip"))
	if err != nil {
		t.Fatal(err)
	}
	if len(quarantined) != 1 {
		t.Fatalf("quarantined partials = %v", quarantined)
	}
	if _, err := memoexport.Read(mustOpen(t, quarantined[0]), mustStatSize(t, quarantined[0])); err == nil {
		t.Fatal("quarantined partial ZIP unexpectedly reopened as valid")
	}
	latest, err := interruptedManager.LatestSuccessful()
	if err != nil {
		t.Fatal(err)
	}
	if latest.ID != completedGen.ID {
		t.Fatalf("latest successful = %s, want complete first generation %s", latest.ID, completedGen.ID)
	}

	// Reopen the one complete generation from the history record and file list.
	firstInspection, err := interruptedManager.InspectGeneration(completedGen.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := inspectionUIDs(firstInspection); strings.Join(got, ",") != "memo-001,memo-002,memo-003" {
		t.Fatalf("reopened first file list = %v", got)
	}
	assertDuplicateFilenamePaths(t, firstInspection, "memo-001", "attachments/att-dup-a/same-name.txt")

	// The next export runs after the disk condition is cleared and the process
	// is restarted. NewManager also performs crash recovery.
	recoveryManager, err := exportbatch.NewManager(root, source)
	if err != nil {
		t.Fatal(err)
	}
	recovery, err := recoveryManager.Run(ctx, exportbatch.RunOptions{
		Username:   "nightly-admin",
		RunID:      "drill-recovery-run",
		ChunkSize:  3,
		ExportTime: fixedTime.Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("recovery run failed: %v", err)
	}
	if recovery.Run.Status != exportbatch.StatusSucceeded {
		t.Fatalf("recovery run status = %s", recovery.Run.Status)
	}
	if len(recovery.Generations) != 2 {
		t.Fatalf("recovery generations = %d, want 2 for five remaining items", len(recovery.Generations))
	}
	finalRemaining, err := recoveryManager.Remaining(ctx, "nightly-admin")
	if err != nil {
		t.Fatal(err)
	}
	if len(finalRemaining) != 0 {
		t.Fatalf("final remaining = %v", itemKeys(finalRemaining))
	}

	allUIDs := map[string]int{}
	var inspected []*exportbatch.Inspection
	for _, generation := range recoveryManager.ListGenerations() {
		if generation.Status != exportbatch.StatusSucceeded {
			continue
		}
		inspection, err := recoveryManager.InspectGeneration(generation.ID)
		if err != nil {
			t.Fatal(err)
		}
		inspected = append(inspected, inspection)
		for _, uid := range inspection.FileUIDs() {
			allUIDs[uid]++
		}
		path, _, err := recoveryManager.GenerationPath(generation.ID)
		if err != nil {
			t.Fatal(err)
		}
		archive, err := memoexport.Read(mustOpen(t, path), mustStatSize(t, path))
		if err != nil {
			t.Fatalf("published archive %s cannot reopen: %v", generation.ID, err)
		}
		if archive.ActualCounts.Memos != generation.ActualCounts.Memos {
			t.Fatalf("history count %d differs reopened count %d", generation.ActualCounts.Memos, archive.ActualCounts.Memos)
		}
		for _, memo := range archive.Memos {
			for _, attachment := range memo.Attachments {
				if attachment.Path == "" {
					continue
				}
				content, err := archive.ReadAttachment(&attachment)
				if err != nil {
					t.Fatalf("read attachment %s: %v", attachment.Path, err)
				}
				expected := source.memos[memo.UID].Attachments
				var want []byte
				for _, candidate := range expected {
					if memoexport.AttachmentPath(candidate.UID, candidate.Filename) == attachment.Path {
						want = candidate.Content
					}
				}
				if !bytes.Equal(content, want) {
					t.Fatalf("attachment bytes mismatch for %s", attachment.Path)
				}
			}
		}
	}
	if len(allUIDs) != len(memos) {
		t.Fatalf("union reopened UIDs = %d, want %d: %v", len(allUIDs), len(memos), allUIDs)
	}
	for _, memo := range memos {
		if allUIDs[memo.UID] != 1 {
			t.Fatalf("memo %s appeared %d times across complete generations", memo.UID, allUIDs[memo.UID])
		}
	}
	assertDuplicateFilenamePathsForAny(t, inspected, "memo-004", "attachments/att-dup-b/same-name.txt")

	// The existing container guard still rejects a repeated ZIP entry path,
	// while same display filename under distinct attachment UIDs is allowed.
	var duplicateBuffer bytes.Buffer
	duplicateWriter := memoexport.NewWriter(&duplicateBuffer, fixedTime)
	if err := duplicateWriter.WriteManifest(&memoexport.Manifest{
		Generator:  memoexport.Generator{Name: "test", Version: "1"},
		ExportTime: memoexport.FormatTime(fixedTime.Unix()),
		Scope:      memoexport.Scope{Kind: memoexport.ScopeKindUser, User: &memoexport.ScopeUser{Username: "dup"}},
		Counts:     &memoexport.Counts{Memos: 1, Attachments: 1},
	}); err != nil {
		t.Fatal(err)
	}
	path := memoexport.AttachmentPath("same-att", "same-name.txt")
	if _, _, err := duplicateWriter.WriteAttachment(path, bytes.NewReader([]byte("first"))); err != nil {
		t.Fatal(err)
	}
	if _, _, err := duplicateWriter.WriteAttachment(path, bytes.NewReader([]byte("second"))); err == nil || !strings.Contains(err.Error(), "duplicate entry") {
		t.Fatalf("duplicate attachment path error = %v, want duplicate entry", err)
	}

	if artifactDir != "" {
		writeDrillArtifacts(t, artifactDir, root, first, remainingAfterInterruption, recovery, inspected, quarantined)
	}
}

func itemKeys(items []exportbatch.Item) []string {
	keys := make([]string, 0, len(items))
	for _, item := range items {
		keys = append(keys, item.Key)
	}
	return keys
}

func inspectionUIDs(inspection *exportbatch.Inspection) []string { return inspection.FileUIDs() }

func assertDuplicateFilenamePaths(t *testing.T, inspection *exportbatch.Inspection, memoUID, wantPath string) {
	t.Helper()
	for _, file := range inspection.Files {
		if file.MemoUID != memoUID {
			continue
		}
		for _, attachment := range file.Attachments {
			if attachment.Filename == "same-name.txt" && attachment.Path == wantPath {
				return
			}
		}
	}
	t.Fatalf("expected duplicate display filename at %s in %+v", wantPath, inspection.Files)
}

func assertDuplicateFilenamePathsForAny(t *testing.T, inspections []*exportbatch.Inspection, memoUID, wantPath string) {
	t.Helper()
	for _, inspection := range inspections {
		for _, file := range inspection.Files {
			if file.MemoUID != memoUID {
				continue
			}
			for _, attachment := range file.Attachments {
				if attachment.Filename == "same-name.txt" && attachment.Path == wantPath {
					return
				}
			}
		}
	}
	t.Fatalf("expected duplicate display filename at %s in reopened inspections", wantPath)
}

func mustOpen(t *testing.T, path string) *os.File {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	return file
}

func mustStatSize(t *testing.T, path string) int64 {
	t.Helper()
	stat, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return stat.Size()
}

func writeDrillArtifacts(t *testing.T, artifactDir, root string, first *exportbatch.RunResult, remaining []exportbatch.Item, recovery *exportbatch.RunResult, inspections []*exportbatch.Inspection, quarantined []string) {
	t.Helper()
	historyData, err := os.ReadFile(filepath.Join(root, exportbatch.HistoryFile))
	if err != nil {
		t.Fatal(err)
	}
	var history exportbatch.History
	if err := json.Unmarshal(historyData, &history); err != nil {
		t.Fatal(err)
	}
	archiveFiles := map[string]any{}
	_ = filepath.WalkDir(filepath.Join(root, exportbatch.ArchivesDir), func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		stat, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		archiveFiles[filepath.ToSlash(rel)] = map[string]any{"size": stat.Size()}
		return nil
	})
	evidence := map[string]any{
		"title":                        "Memos nightly export interruption recovery drill",
		"generatedAt":                  time.Now().UTC().Format(time.RFC3339),
		"batchRoot":                    root,
		"injectedFailure":              errInjectedDiskFull.Error(),
		"interruptedRun":               first.Run,
		"interruptedGenerations":       first.Generations,
		"remainingAfterInterruption":   itemKeys(remaining),
		"recoveryRun":                  recovery.Run,
		"recoveryGenerations":          recovery.Generations,
		"history":                      history,
		"reopenedInspections":          inspections,
		"publishedArchiveFiles":        archiveFiles,
		"quarantinedPartialFiles":      quarantined,
		"duplicateFilenameAttachment":  "same display filename kept under distinct attachment UID paths; repeated ZIP path rejected by memoexport.Writer",
		"ordinaryDailyExportUnchanged": "core/memoexport.Writer and server/api.WriteMemoExport were not replaced; batch uses the same Writer and record conversion pattern",
	}
	data, err := json.MarshalIndent(evidence, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(artifactDir, "recovery-evidence.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	var report strings.Builder
	fmt.Fprintf(&report, "# Export recovery drill\n\n")
	fmt.Fprintf(&report, "- Generated: %s\n", evidence["generatedAt"])
	fmt.Fprintf(&report, "- Batch root: `%s`\n", root)
	fmt.Fprintf(&report, "- Injected interruption: %s\n\n", errInjectedDiskFull.Error())
	fmt.Fprintf(&report, "## Export history\n\n")
	fmt.Fprintf(&report, "| Run | Generation | Status | Memos (actual/manifest) | Archive | Error |\n| --- | --- | --- | --- | --- | --- |\n")
	for _, generation := range history.Generations {
		manifest := 0
		if generation.ManifestCounts != nil {
			manifest = generation.ManifestCounts.Memos
		}
		fmt.Fprintf(&report, "| %s | %s #%d | %s | %d/%d | `%s` | %s |\n", generation.RunID, generation.ID, generation.Sequence, generation.Status, generation.ActualCounts.Memos, manifest, generation.ArchiveFile, generation.Error)
	}
	fmt.Fprintf(&report, "\n## Reopened file lists\n\n")
	for _, inspection := range inspections {
		fmt.Fprintf(&report, "### %s (`%s`)\n\n", inspection.GenerationID, inspection.ArchiveFile)
		for _, file := range inspection.Files {
			fmt.Fprintf(&report, "- memo `%s` -> `%s`, content `%s`\n", file.MemoUID, file.RecordPath, file.ContentPath)
			for _, attachment := range file.Attachments {
				fmt.Fprintf(&report, "  - attachment `%s` %s (%d bytes) `%s`\n", attachment.UID, attachment.Filename, attachment.Size, attachment.Path)
			}
		}
		if len(inspection.Warnings) > 0 {
			fmt.Fprintf(&report, "\nWarnings:\n")
			for _, warning := range inspection.Warnings {
				fmt.Fprintf(&report, "- %s\n", warning)
			}
		}
	}
	fmt.Fprintf(&report, "\n## Recovery conclusion\n\n")
	fmt.Fprintf(&report, "The interrupted generation has no published archive and remains `%s`; its five unacknowledged items were exported by the recovery run. Reopening all successful archives yields exactly the eight seeded Memo UIDs once each.\n", exportbatch.StatusInterrupted)
	if err := os.WriteFile(filepath.Join(artifactDir, "recovery-report.md"), []byte(report.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}
