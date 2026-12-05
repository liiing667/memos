package exportbatch

import (
	"os"

	"github.com/pkg/errors"

	"github.com/usememos/memos/core/memoexport"
)

// inspectArchiveFile reopens a ZIP and derives the management view from the
// records and entries actually present. Manifest counts are retained only as
// the planned comparison value.
func inspectArchiveFile(path, generationID, archiveFile string) (*Inspection, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, errors.Wrap(err, "open archive")
	}
	stat, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, errors.Wrap(err, "stat archive")
	}
	archive, err := memoexport.Read(file, stat.Size())
	_ = file.Close()
	if err != nil {
		return nil, err
	}
	inspection := &Inspection{
		GenerationID: generationID,
		ArchiveFile:  archiveFile,
		ActualCounts: archive.ActualCounts,
		Warnings:     make([]string, 0, len(archive.Warnings)),
		Files:        make([]FileEntry, 0, len(archive.Memos)),
	}
	if archive.Manifest.Counts != nil {
		inspection.ManifestCounts = *archive.Manifest.Counts
	}
	if archive.Manifest.Scope.User != nil {
		inspection.ScopeUsername = archive.Manifest.Scope.User.Username
	}
	for _, warning := range archive.Warnings {
		inspection.Warnings = append(inspection.Warnings, warning.String())
	}
	for _, memo := range archive.Memos {
		entry := FileEntry{
			MemoUID:     memo.UID,
			RecordPath:  memoexport.RecordPath(memo.UID),
			ContentPath: memo.ContentPath,
			Attachments: make([]AttachmentEntry, 0, len(memo.Attachments)),
		}
		for _, attachment := range memo.Attachments {
			entry.Attachments = append(entry.Attachments, AttachmentEntry{
				UID:      attachment.UID,
				Filename: attachment.Filename,
				Path:     attachment.Path,
				SHA256:   attachment.SHA256,
				Size:     attachment.Size,
			})
		}
		inspection.Files = append(inspection.Files, entry)
	}
	return inspection, nil
}

// FileUIDs returns the memo UIDs in reopened order.
func (i *Inspection) FileUIDs() []string {
	uids := make([]string, 0, len(i.Files))
	for _, file := range i.Files {
		uids = append(uids, file.MemoUID)
	}
	return uids
}
