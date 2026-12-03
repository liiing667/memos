package email

import (
	"math/rand/v2"
	"mime"
	"net/mail"
	"strings"
	"testing"
)

// decodeSubject formats a message and decodes its Subject header, mirroring
// what a receiving mail client does.
func decodeSubject(t *testing.T, subject string) string {
	t.Helper()
	msg := Message{To: []string{"user@example.com"}, Subject: subject, Body: "body"}
	formatted := msg.Format("sender@example.com", "Sender")
	parsed, err := mail.ReadMessage(strings.NewReader(formatted))
	if err != nil {
		t.Fatalf("formatted message does not parse: %v", err)
	}
	decoded, err := new(mime.WordDecoder).DecodeHeader(parsed.Header.Get("Subject"))
	if err != nil {
		t.Fatalf("subject decode failed: %v", err)
	}
	return decoded
}

func assertHeadersWithinHardLimit(t *testing.T, formatted string) {
	t.Helper()
	headers, _, _ := strings.Cut(formatted, "\r\n\r\n")
	for _, line := range strings.Split(headers, "\r\n") {
		if len(line) > 998 {
			t.Fatalf("header line of %d octets exceeds the RFC 5322 hard limit", len(line))
		}
		for _, r := range line {
			if r > 127 {
				t.Fatalf("header contains raw non-ASCII text: %q", line)
			}
		}
	}
}

func TestLongASCIISubjectStaysWithinHeaderLimit(t *testing.T) {
	subject := strings.Repeat("a", 5000)
	msg := Message{To: []string{"user@example.com"}, Subject: subject, Body: "body"}
	formatted := msg.Format("sender@example.com", "Sender")
	assertHeadersWithinHardLimit(t, formatted)
	if got := decodeSubject(t, subject); got != subject {
		t.Fatalf("long ASCII subject round trip = %d octets, want %d", len(got), len(subject))
	}
}

func TestLongMixedSubjectRoundTrip(t *testing.T) {
	subject := strings.Repeat("a", 500) + " 世界 " + strings.Repeat("b", 500)
	msg := Message{To: []string{"user@example.com"}, Subject: subject, Body: "body"}
	assertHeadersWithinHardLimit(t, msg.Format("sender@example.com", "Sender"))
	if got := decodeSubject(t, subject); got != subject {
		t.Fatalf("mixed subject round trip mismatch: got %d octets, want %d", len(got), len(subject))
	}
}

func TestShortASCIISubjectStaysLiteral(t *testing.T) {
	subject := "[Memos] Alice commented on your memo"
	msg := Message{To: []string{"user@example.com"}, Subject: subject, Body: "body"}
	formatted := msg.Format("sender@example.com", "Sender")
	if !strings.Contains(formatted, "Subject: "+subject+"\r\n") {
		t.Fatalf("short ASCII subject was not kept literal:\n%s", formatted)
	}
}

func TestSubjectSpacesSurviveRoundTrip(t *testing.T) {
	subject := "[Memos] 李雷的空间 " + strings.Repeat("通知 ", 50) + "end"
	if got := decodeSubject(t, subject); got != subject {
		t.Fatalf("subject spacing not preserved: got %d runes, want %d", len([]rune(got)), len([]rune(subject)))
	}
}

func TestEncodedWordsRespectLengthBound(t *testing.T) {
	for _, n := range []int{60, 64, 65, 100, 1000} {
		encoded := encodeHeaderText(strings.Repeat("界", n))
		for _, word := range strings.Fields(encoded) {
			if len(word) > encodedWordMaxLength {
				t.Fatalf("n=%d encoded word is %d octets, want <= %d", n, len(word), encodedWordMaxLength)
			}
		}
	}
}

func TestSpecialCharactersInSubjectRoundTrip(t *testing.T) {
	subject := "a=b?c_d 李雷 =? test"
	if got := decodeSubject(t, subject); got != subject {
		t.Fatalf("special character round trip mismatch:\n got %q\nwant %q", got, subject)
	}
}

func TestMessageWithAttachmentIsMultipart(t *testing.T) {
	msg := Message{
		To:      []string{"user@example.com"},
		Subject: "Export",
		Body:    "<h1>hello</h1>",
		IsHTML:  true,
		Attachments: []*Attachment{
			{Filename: "报告.md", ContentType: "text/markdown", Content: []byte("# title\n")},
		},
	}
	formatted := msg.Format("sender@example.com", "Sender")
	headers, body, _ := strings.Cut(formatted, "\r\n\r\n")
	if !strings.Contains(headers, "Content-Type: multipart/mixed;") {
		t.Fatalf("attachment email is not multipart:\n%s", headers)
	}
	if !strings.Contains(body, "Content-Disposition: attachment;") {
		t.Fatalf("attachment part is missing its disposition")
	}
	parsed, err := mail.ReadMessage(strings.NewReader(formatted))
	if err != nil {
		t.Fatalf("multipart message does not parse: %v", err)
	}
	mediaType, params, err := mime.ParseMediaType(parsed.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/mixed" {
		t.Fatalf("unexpected media type %q: %v", mediaType, err)
	}
	if !strings.Contains(body, "--"+params["boundary"]+"--") {
		t.Fatalf("multipart closing boundary is missing")
	}
}

func TestAttachmentBase64BodyLinesAreBounded(t *testing.T) {
	msg := Message{
		To:          []string{"user@example.com"},
		Subject:     "Big file",
		Body:        "body",
		Attachments: []*Attachment{{Filename: "blob.bin", Content: []byte(strings.Repeat("A", 4096))}},
	}
	formatted := msg.Format("sender@example.com", "Sender")
	for _, line := range strings.Split(formatted, "\r\n") {
		if len(line) > 76 && !strings.HasPrefix(line, "Subject:") &&
			!strings.HasPrefix(line, "From:") && !strings.HasPrefix(line, " ") {
			t.Fatalf("body line of %d octets exceeds the base64 wrap width", len(line))
		}
	}
}

func TestAttachmentFilenameEncoding(t *testing.T) {
	msg := Message{
		To:          []string{"user@example.com"},
		Subject:     "Files",
		Body:        "body",
		Attachments: []*Attachment{{Filename: "月度报告.pdf", Content: []byte("data")}},
	}
	formatted := msg.Format("sender@example.com", "Sender")
	// RFC 2231 UTF-8 parameter carries the real filename.
	if !strings.Contains(formatted, "filename*=utf-8''") {
		t.Fatalf("missing RFC 2231 filename parameter:\n%s", formatted)
	}
	// The legacy parameter stays ASCII-only.
	for _, line := range strings.Split(formatted, "\r\n") {
		if strings.HasPrefix(line, " filename=") {
			for _, r := range line {
				if r > 127 {
					t.Fatalf("legacy filename parameter is not ASCII: %q", line)
				}
			}
		}
	}
	// An ASCII filename keeps a readable legacy value.
	plainMsg := Message{
		To:          []string{"user@example.com"},
		Subject:     "Plain",
		Body:        "body",
		Attachments: []*Attachment{{Filename: "report.txt", Content: []byte("data")}},
	}
	plain := plainMsg.Format("sender@example.com", "Sender")
	if !strings.Contains(plain, `filename="report.txt"`) {
		t.Fatalf("ASCII filename not preserved:\n%s", plain)
	}
}

func TestSubjectEncodingProperty(t *testing.T) {
	runes := []rune("aZ09 =?_李雷的空间Zoë🎉通知abcdefghij()<>@,;:.[]%&*+#$!~|^/")
	for trial := 0; trial < 500; trial++ {
		var sb strings.Builder
		for range rand.IntN(400) + 1 {
			sb.WriteRune(runes[rand.IntN(len(runes))])
		}
		subject := strings.Join(strings.Fields(sb.String()), " ")
		if subject == "" {
			continue
		}
		msg := Message{To: []string{"user@example.com"}, Subject: subject, Body: "body"}
		formatted := msg.Format("sender@example.com", "Sender")
		assertHeadersWithinHardLimit(t, formatted)
		if got := decodeSubject(t, subject); got != subject {
			t.Fatalf("trial %d round trip mismatch", trial)
		}
	}
}
