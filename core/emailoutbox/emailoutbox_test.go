package emailoutbox

import (
	"testing"
	"time"

	"github.com/usememos/memos/store"
)

func TestBackoffDelayGrowsExponentiallyAndCaps(t *testing.T) {
	cases := []struct {
		attempts int32
		want     time.Duration
	}{
		{1, 30 * time.Second},
		{2, 60 * time.Second},
		{3, 120 * time.Second},
		{4, 240 * time.Second},
		{10, maxBackoff},
		{100, maxBackoff},
	}
	for _, tc := range cases {
		if got := backoffDelay(tc.attempts); got != tc.want {
			t.Errorf("backoffDelay(%d) = %v, want %v", tc.attempts, got, tc.want)
		}
	}
}

func TestTruncateBoundsErrorLength(t *testing.T) {
	short := "smtp error"
	if got := truncate(short, maxErrorLength); got != short {
		t.Fatalf("short error was modified: %q", got)
	}
	long := make([]byte, maxErrorLength*2)
	for i := range long {
		long[i] = 'x'
	}
	got := truncate(string(long), maxErrorLength)
	if len(got) != maxErrorLength {
		t.Fatalf("truncated length = %d, want %d", len(got), maxErrorLength)
	}
}

func TestDecodeRoundTripsConfigAndMessage(t *testing.T) {
	original := &store.EmailOutbox{
		ConfigJSON:  `{"SMTPHost":"smtp.example.com","SMTPPort":587,"FromEmail":"bot@example.com"}`,
		MessageJSON: `{"To":["u@example.com"],"Subject":"hi","Body":"body","Attachments":[{"Filename":"a.txt","Content":"aGk="}]}`,
	}
	config, message, err := decode(original)
	if err != nil {
		t.Fatalf("decode failed: %v", err)
	}
	if config.SMTPHost != "smtp.example.com" || config.SMTPPort != 587 || config.FromEmail != "bot@example.com" {
		t.Fatalf("config not preserved: %+v", config)
	}
	if len(message.To) != 1 || message.To[0] != "u@example.com" || message.Subject != "hi" || message.Body != "body" {
		t.Fatalf("message fields not preserved: %+v", message)
	}
	if len(message.Attachments) != 1 || message.Attachments[0].Filename != "a.txt" {
		t.Fatalf("attachment not preserved: %+v", message.Attachments)
	}
}

func TestDecodeRejectsCorruptPayload(t *testing.T) {
	if _, _, err := decode(&store.EmailOutbox{ConfigJSON: "{not json", MessageJSON: "{}"}); err == nil {
		t.Fatal("expected error decoding corrupt config")
	}
	if _, _, err := decode(&store.EmailOutbox{ConfigJSON: "{}", MessageJSON: "{bad"}); err == nil {
		t.Fatal("expected error decoding corrupt message")
	}
}
