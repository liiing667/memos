package mcp

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/pkg/errors"
	_ "modernc.org/sqlite"
)

const (
	confirmationTokenArgument = "confirmationToken"
	confirmationTokenPrefix   = "mcpconf_"

	// defaultConfirmationTTL bounds how long a deterministic preview can be
	// confirmed. The ledger persists expiry, so a restart never turns an expired
	// preview back into a usable token.
	defaultConfirmationTTL = 10 * time.Minute

	confirmationWaitInterval = 20 * time.Millisecond
	confirmationWaitTimeout  = 10 * time.Second
)

type confirmationStatus string

const (
	confirmationStatusPending   confirmationStatus = "pending"
	confirmationStatusExecuting confirmationStatus = "executing"
	confirmationStatusExecuted  confirmationStatus = "executed"
	confirmationStatusFailed    confirmationStatus = "failed"
	confirmationStatusExpired   confirmationStatus = "expired"
	confirmationStatusRejected  confirmationStatus = "rejected"
)

// confirmationGate identifies a curated MCP operation that must pass through
// the preview-and-token protocol.
type confirmationGate struct {
	Action      string
	ToolName    string
	OperationID string
}

// ConfirmationRecord is the durable state for one preview token. The token
// itself is returned to the client; only its SHA-256 digest is stored.
type ConfirmationRecord struct {
	TokenHash          string
	TokenPrefix        string
	Action             string
	ToolName           string
	OperationID        string
	ArgumentsCanonical string
	ActorKey           string
	ActorName          string
	PreviewJSON        string
	Fingerprint        string
	SnapshotJSON       string
	Status             confirmationStatus
	CreatedAt          time.Time
	ExpiresAt          time.Time
	ConsumedAt         *time.Time
	ResultJSON         string
	Error              string
}

type confirmationLedger interface {
	Put(ctx context.Context, record *ConfirmationRecord) error
	Get(ctx context.Context, tokenHash string) (*ConfirmationRecord, error)
	ClaimPending(ctx context.Context, tokenHash string, now time.Time) (bool, error)
	SetStatus(ctx context.Context, tokenHash string, status confirmationStatus, message string, resultJSON string) error
	Close() error
}

// confirmationService creates tokens and owns the configured lifetime/clock.
// Storage is behind confirmationLedger so unit tests can use the in-memory
// implementation while production uses a durable SQLite ledger in the data dir.
type confirmationService struct {
	ledger confirmationLedger
	ttl    time.Duration
	now    func() time.Time
}

func newConfirmationService(ledger confirmationLedger, ttl time.Duration) *confirmationService {
	if ttl <= 0 {
		ttl = defaultConfirmationTTL
	}
	return &confirmationService{ledger: ledger, ttl: ttl, now: time.Now}
}

func newProductionConfirmationService(dataDir string) (*confirmationService, error) {
	ledger, err := newConfirmationLedger(dataDir)
	if err != nil {
		return nil, err
	}
	return newConfirmationService(ledger, confirmationTTLFromEnvironment()), nil
}

func confirmationTTLFromEnvironment() time.Duration {
	raw := strings.TrimSpace(os.Getenv("MEMOS_MCP_CONFIRMATION_TTL"))
	if raw == "" {
		return defaultConfirmationTTL
	}
	ttl, err := time.ParseDuration(raw)
	if err != nil || ttl <= 0 {
		return defaultConfirmationTTL
	}
	return ttl
}

func (s *confirmationService) newToken() (token string, tokenHash string, tokenPrefix string, err error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", "", "", errors.Wrap(err, "failed to generate confirmation token")
	}
	token = confirmationTokenPrefix + hex.EncodeToString(raw)
	tokenHash = hashConfirmationToken(token)
	tokenPrefix = token[:len(confirmationTokenPrefix)+8]
	return token, tokenHash, tokenPrefix, nil
}

func hashConfirmationToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func canonicalConfirmationArguments(arguments map[string]any) string {
	clean := make(map[string]any, len(arguments))
	for key, value := range arguments {
		if key == confirmationTokenArgument {
			continue
		}
		clean[key] = value
	}
	data, err := json.Marshal(clean)
	if err != nil {
		// All MCP arguments are JSON-decoded values, which are always marshalable.
		return fmt.Sprintf("%#v", clean)
	}
	return string(data)
}

func deterministicFingerprint(parts ...any) string {
	hasher := sha256.New()
	encoder := json.NewEncoder(hasher)
	encoder.SetEscapeHTML(false)
	for _, part := range parts {
		_ = encoder.Encode(part)
	}
	return "sha256:" + hex.EncodeToString(hasher.Sum(nil))
}

type memoryConfirmationLedger struct {
	mu      sync.Mutex
	records map[string]*ConfirmationRecord
}

func newMemoryConfirmationLedger() *memoryConfirmationLedger {
	return &memoryConfirmationLedger{records: map[string]*ConfirmationRecord{}}
}

func (l *memoryConfirmationLedger) Put(_ context.Context, record *ConfirmationRecord) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	copied := *record
	l.records[record.TokenHash] = &copied
	return nil
}

func (l *memoryConfirmationLedger) Get(_ context.Context, tokenHash string) (*ConfirmationRecord, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	record, ok := l.records[tokenHash]
	if !ok {
		return nil, nil
	}
	copied := *record
	return &copied, nil
}

func (l *memoryConfirmationLedger) ClaimPending(_ context.Context, tokenHash string, now time.Time) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	record, ok := l.records[tokenHash]
	if !ok || record.Status != confirmationStatusPending || !record.ExpiresAt.After(now) {
		return false, nil
	}
	record.Status = confirmationStatusExecuting
	consumedAt := now
	record.ConsumedAt = &consumedAt
	return true, nil
}

func (l *memoryConfirmationLedger) SetStatus(_ context.Context, tokenHash string, status confirmationStatus, message string, resultJSON string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	record, ok := l.records[tokenHash]
	if !ok {
		return nil
	}
	record.Status = status
	record.Error = message
	if resultJSON != "" {
		record.ResultJSON = resultJSON
	}
	return nil
}

func (l *memoryConfirmationLedger) Close() error { return nil }

const confirmationLedgerSchema = `
CREATE TABLE IF NOT EXISTS mcp_confirmations (
	token_hash TEXT PRIMARY KEY,
	token_prefix TEXT NOT NULL,
	action TEXT NOT NULL,
	tool_name TEXT NOT NULL,
	operation_id TEXT NOT NULL,
	arguments_canonical TEXT NOT NULL,
	actor_key TEXT NOT NULL,
	actor_name TEXT NOT NULL DEFAULT '',
	preview_json TEXT NOT NULL,
	fingerprint TEXT NOT NULL,
	snapshot_json TEXT NOT NULL,
	status TEXT NOT NULL,
	created_at_unix_nano INTEGER NOT NULL,
	expires_at_unix_nano INTEGER NOT NULL,
	consumed_at_unix_nano INTEGER,
	result_json TEXT NOT NULL DEFAULT '',
	error TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_mcp_confirmations_status_expiry
	ON mcp_confirmations(status, expires_at_unix_nano);
`

type sqliteConfirmationLedger struct {
	db *sql.DB
}

func newConfirmationLedger(dataDir string) (confirmationLedger, error) {
	if strings.TrimSpace(dataDir) == "" {
		return newMemoryConfirmationLedger(), nil
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, errors.Wrap(err, "failed to create MCP confirmation data directory")
	}
	dsn := filepath.Join(dataDir, "mcp-confirmations.db") +
		"?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(0)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, errors.Wrap(err, "failed to open MCP confirmation ledger")
	}
	db.SetMaxOpenConns(4)
	if _, err := db.ExecContext(context.Background(), confirmationLedgerSchema); err != nil {
		_ = db.Close()
		return nil, errors.Wrap(err, "failed to initialize MCP confirmation ledger schema")
	}
	return &sqliteConfirmationLedger{db: db}, nil
}

func (l *sqliteConfirmationLedger) Put(ctx context.Context, record *ConfirmationRecord) error {
	_, err := l.db.ExecContext(ctx, `
INSERT INTO mcp_confirmations (
	token_hash, token_prefix, action, tool_name, operation_id, arguments_canonical,
	actor_key, actor_name, preview_json, fingerprint, snapshot_json, status,
	created_at_unix_nano, expires_at_unix_nano, consumed_at_unix_nano, result_json, error
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		record.TokenHash, record.TokenPrefix, record.Action, record.ToolName, record.OperationID,
		record.ArgumentsCanonical, record.ActorKey, record.ActorName, record.PreviewJSON,
		record.Fingerprint, record.SnapshotJSON, string(record.Status),
		record.CreatedAt.UnixNano(), record.ExpiresAt.UnixNano(), nullableTimeNano(record.ConsumedAt),
		record.ResultJSON, record.Error,
	)
	return errors.Wrap(err, "failed to persist MCP confirmation")
}

func (l *sqliteConfirmationLedger) Get(ctx context.Context, tokenHash string) (*ConfirmationRecord, error) {
	var record ConfirmationRecord
	var status string
	var createdAtNano, expiresAtNano int64
	var consumedAt sql.NullInt64
	err := l.db.QueryRowContext(ctx, `
SELECT token_hash, token_prefix, action, tool_name, operation_id, arguments_canonical,
	actor_key, actor_name, preview_json, fingerprint, snapshot_json, status,
	created_at_unix_nano, expires_at_unix_nano, consumed_at_unix_nano, result_json, error
FROM mcp_confirmations WHERE token_hash = ?`, tokenHash).Scan(
		&record.TokenHash, &record.TokenPrefix, &record.Action, &record.ToolName,
		&record.OperationID, &record.ArgumentsCanonical, &record.ActorKey, &record.ActorName,
		&record.PreviewJSON, &record.Fingerprint, &record.SnapshotJSON, &status,
		&createdAtNano, &expiresAtNano, &consumedAt, &record.ResultJSON, &record.Error,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.Wrap(err, "failed to read MCP confirmation")
	}
	record.Status = confirmationStatus(status)
	record.CreatedAt = time.Unix(0, createdAtNano).UTC()
	record.ExpiresAt = time.Unix(0, expiresAtNano).UTC()
	if consumedAt.Valid {
		consumed := time.Unix(0, consumedAt.Int64).UTC()
		record.ConsumedAt = &consumed
	}
	return &record, nil
}

func (l *sqliteConfirmationLedger) ClaimPending(ctx context.Context, tokenHash string, now time.Time) (bool, error) {
	result, err := l.db.ExecContext(ctx, `
UPDATE mcp_confirmations
SET status = ?, consumed_at_unix_nano = ?
WHERE token_hash = ? AND status = ? AND expires_at_unix_nano > ?`,
		string(confirmationStatusExecuting), now.UnixNano(), tokenHash,
		string(confirmationStatusPending), now.UnixNano())
	if err != nil {
		return false, errors.Wrap(err, "failed to claim MCP confirmation")
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, errors.Wrap(err, "failed to read MCP confirmation claim result")
	}
	return affected == 1, nil
}

func (l *sqliteConfirmationLedger) SetStatus(ctx context.Context, tokenHash string, status confirmationStatus, message string, resultJSON string) error {
	_, err := l.db.ExecContext(ctx, `
UPDATE mcp_confirmations SET status = ?, error = ?, result_json = CASE WHEN ? != '' THEN ? ELSE result_json END
WHERE token_hash = ?`, string(status), message, resultJSON, resultJSON, tokenHash)
	return errors.Wrap(err, "failed to update MCP confirmation status")
}

func (l *sqliteConfirmationLedger) Close() error { return l.db.Close() }

func nullableTimeNano(value *time.Time) any {
	if value == nil {
		return nil
	}
	return value.UnixNano()
}
