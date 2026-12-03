package email

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/mail"
	"strconv"
	"strings"
	"time"
)

// Message represents an email message to be sent.
type Message struct {
	To      []string // Required: recipient email addresses
	Cc      []string // Optional: carbon copy recipients
	Bcc     []string // Optional: blind carbon copy recipients
	Subject string   // Required: email subject
	Body    string   // Required: email body content
	IsHTML  bool     // Whether the body is HTML (default: false for plain text)
	ReplyTo string   // Optional: reply-to address
	// Attachments are optional files delivered alongside the body.
	Attachments []*Attachment
}

// Attachment is a file attached to an email message. Content is held in
// memory because notification emails only carry small exported artifacts.
type Attachment struct {
	// Filename is the name offered to the recipient. It is sanitized and
	// RFC 2047 encoded when it contains non-ASCII characters.
	Filename string
	// ContentType is the MIME media type, e.g. "application/pdf". Empty
	// defaults to application/octet-stream.
	ContentType string
	// Content is the raw file content.
	Content []byte
}

// Validate checks that the message has all required fields.
func (m *Message) Validate() error {
	if len(m.To) == 0 {
		return errors.New("at least one recipient is required")
	}
	if m.Subject == "" {
		return errors.New("subject is required")
	}
	if m.Body == "" {
		return errors.New("body is required")
	}
	return nil
}

// Format creates an RFC 5322 formatted email message.
func (m *Message) Format(fromEmail, fromName string) string {
	var sb strings.Builder
	fromEmail = sanitizeEmailHeaderValue(fromEmail)
	fromName = sanitizeEmailHeaderValue(fromName)
	to := sanitizeEmailHeaderValues(m.To)
	cc := sanitizeEmailHeaderValues(m.Cc)
	replyTo := sanitizeEmailHeaderValue(m.ReplyTo)
	// Header values must be ASCII. RFC 2047 encodes UTF-8 text such as
	// nicknames and Space titles; a long ASCII-only run is encoded too and
	// split into multiple encoded words so no header line can approach the
	// RFC 5322 998-octet hard limit.
	subject := encodeHeaderText(sanitizeEmailHeaderValue(m.Subject))

	// From header. net/mail quotes an ASCII display name that contains RFC
	// 5322 specials and RFC 2047 encodes a non-ASCII one, choosing an
	// encoding whose words stay valid inside a phrase.
	writeHeader(&sb, "From", (&mail.Address{Name: fromName, Address: fromEmail}).String())

	// To header
	writeHeader(&sb, "To", strings.Join(to, ", "))

	// Cc header (optional)
	if len(cc) > 0 {
		writeHeader(&sb, "Cc", strings.Join(cc, ", "))
	}

	// Reply-To header (optional)
	if replyTo != "" {
		writeHeader(&sb, "Reply-To", replyTo)
	}

	// Subject header
	writeHeader(&sb, "Subject", subject)

	// Date header (RFC 5322 format)
	fmt.Fprintf(&sb, "Date: %s\r\n", time.Now().Format(time.RFC1123Z))

	// MIME headers
	sb.WriteString("MIME-Version: 1.0\r\n")

	if len(m.Attachments) > 0 {
		boundary := randomMIMEBoundary()
		sb.WriteString("Content-Type: multipart/mixed; boundary=\"" + boundary + "\"\r\n")

		// Empty line separating headers from body
		sb.WriteString("\r\n")

		sb.WriteString("--" + boundary + "\r\n")
		sb.WriteString("Content-Type: " + bodyContentType(m.IsHTML) + "; charset=utf-8\r\n")
		sb.WriteString("Content-Transfer-Encoding: 8bit\r\n")
		sb.WriteString("\r\n")
		sb.WriteString(m.Body)
		sb.WriteString("\r\n")

		for _, attachment := range m.Attachments {
			if attachment == nil {
				continue
			}
			writeAttachmentPart(&sb, attachment, boundary)
		}
		sb.WriteString("--" + boundary + "--\r\n")
		return sb.String()
	}

	// Content-Type header
	sb.WriteString("Content-Type: " + bodyContentType(m.IsHTML) + "; charset=utf-8\r\n")

	// Empty line separating headers from body
	sb.WriteString("\r\n")

	// Body
	sb.WriteString(m.Body)

	return sb.String()
}

func bodyContentType(isHTML bool) string {
	if isHTML {
		return "text/html"
	}
	return "text/plain"
}

func writeAttachmentPart(sb *strings.Builder, attachment *Attachment, boundary string) {
	contentType := strings.TrimSpace(attachment.ContentType)
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	filename := sanitizeEmailHeaderValue(attachment.Filename)
	if filename == "" {
		filename = "attachment.bin"
	}
	// RFC 2231 carries a possibly non-ASCII filename as a percent-encoded
	// UTF-8 parameter, which every modern client understands; a plain ASCII
	// fallback keeps older clients working.
	encodedFilename := rfc2231Encode(filename)

	sb.WriteString("--" + boundary + "\r\n")
	sb.WriteString("Content-Type: " + contentType + ";\r\n")
	sb.WriteString(" name=\"" + asciiFallbackFilename(filename) + "\"\r\n")
	sb.WriteString("Content-Transfer-Encoding: base64\r\n")
	sb.WriteString("Content-Disposition: attachment;\r\n")
	sb.WriteString(" filename=\"" + asciiFallbackFilename(filename) + "\";\r\n")
	sb.WriteString(" filename*=utf-8''" + encodedFilename + "\r\n")
	sb.WriteString("\r\n")

	encoded := base64.StdEncoding.EncodeToString(attachment.Content)
	// RFC 5322 limits body lines to 998 octets; base64 is wrapped at 76.
	for len(encoded) > 76 {
		sb.WriteString(encoded[:76])
		sb.WriteString("\r\n")
		encoded = encoded[76:]
	}
	if encoded != "" {
		sb.WriteString(encoded)
		sb.WriteString("\r\n")
	}
}

// rfc2231Encode percent-encodes a filename for an RFC 2231 filename*
// parameter. Unreserved characters stay literal; everything else, including
// non-ASCII UTF-8 bytes and spaces, is percent-encoded.
func rfc2231Encode(value string) string {
	var sb strings.Builder
	for _, b := range []byte(value) {
		if isRFC2231TokenByte(b) {
			sb.WriteByte(b)
			continue
		}
		fmt.Fprintf(&sb, "%%%02X", b)
	}
	return sb.String()
}

func isRFC2231TokenByte(b byte) bool {
	switch {
	case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9':
		return true
	}
	switch b {
	case '-', '_', '.', '!', '~', '*', '\'', '(', ')':
		return true
	}
	return false
}

// asciiFallbackFilename strips non-ASCII characters for the legacy filename
// parameter, replacing runs of them with a single underscore so the result is
// always a valid quoted ASCII token.
func asciiFallbackFilename(value string) string {
	var sb strings.Builder
	lastUnderscore := false
	for _, r := range value {
		if r <= 127 && r != '"' && r != '\\' {
			sb.WriteRune(r)
			lastUnderscore = false
			continue
		}
		if !lastUnderscore {
			sb.WriteByte('_')
			lastUnderscore = true
		}
	}
	result := strings.Trim(sb.String(), "_")
	if result == "" {
		return "attachment.bin"
	}
	return result
}

func randomMIMEBoundary() string {
	var raw [16]byte
	if _, err := io.ReadFull(rand.Reader, raw[:]); err != nil {
		// rand.Reader must not fail in practice; fall back to a fixed but
		// still unique-per-process boundary so message generation never does.
		return "memos-boundary-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	}
	return "memos-" + base64.RawURLEncoding.EncodeToString(raw[:])
}

// encodedWordMaxLength bounds a single RFC 2047 encoded word. The standard
// recommends at most 75 octets including the "=?utf-8?q?" prefix and "?="
// suffix, leaving 64 octets for the encoded payload.
const encodedWordMaxLength = 75

// encodeHeaderText renders a sanitized header value as ASCII-safe text.
//
// Whitespace-separated tokens that are plain ASCII stay literal, so ordinary
// short subjects and addresses are byte-identical to the previous output. Any
// token that contains non-ASCII text or is too long for one header line is
// encoded with RFC 2047 quoted-printable words. Long tokens are split at rune
// boundaries, so a long ASCII-only subject no longer produces a single
// multi-thousand-octet word that strict SMTP servers reject.
//
// Two kinds of space appear in the output. Spaces between encoded words that
// encode the same original token are required by RFC 2047 syntax and are
// removed again when the header is decoded, so the token is reconstructed.
// Spaces between original tokens are emitted as literal linear white space,
// which decoding preserves, keeping the original subject spacing intact.
func encodeHeaderText(value string) string {
	const prefix = "=?utf-8?q?"
	const suffix = "?="
	maxPayload := encodedWordMaxLength - len(prefix) - len(suffix)

	type headerElement struct {
		text    string // rendered text (literal token or encoded words)
		encoded bool   // true when text is one or more RFC 2047 encoded words
	}

	elements := make([]headerElement, 0, len(value))
	for _, token := range strings.Split(value, " ") {
		if token == "" {
			// Sanitization collapses runs of spaces, so empty tokens only
			// occur at boundaries; skip them.
			continue
		}
		// When the previous element was also encoded, an original space
		// cannot be emitted as literal linear white space: RFC 2047 decoding
		// removes white space that sits between two encoded words. Bake the
		// space into this token as the Q-encoding "_" marker before the
		// token is split into words, so word lengths and separators stay
		// correct. A literal neighbor keeps the space literal instead.
		if len(elements) > 0 && elements[len(elements)-1].encoded && tokenNeedsEncoding(token) {
			token = " " + token
		}
		if !tokenNeedsEncoding(token) {
			elements = append(elements, headerElement{text: token, encoded: false})
			continue
		}
		elements = append(elements, headerElement{text: encodeTokenWords(token, prefix, suffix, maxPayload), encoded: true})
	}

	var result strings.Builder
	for i, element := range elements {
		if i > 0 {
			// Literal linear white space separates the rendered elements and
			// gives writeHeader a fold point. When both sides are encoded,
			// the original space is already carried as "_" inside the second
			// element, so this separating space is removed on decode without
			// losing the original one.
			result.WriteByte(' ')
		}
		result.WriteString(element.text)
	}
	return result.String()
}

// encodeTokenWords Q-encodes token into RFC 2047 encoded words, each no
// longer than encodedWordMaxLength octets, joined by the linear white space
// RFC 2047 requires between adjacent encoded words. A reader removes that
// white space, reconstructing token exactly.
func encodeTokenWords(token, prefix, suffix string, maxPayload int) string {
	var payload strings.Builder
	var words []string
	flush := func() {
		if payload.Len() == 0 {
			return
		}
		words = append(words, prefix+payload.String()+suffix)
		payload.Reset()
	}
	for _, r := range token {
		chunk := qEncodeRune(r)
		if payload.Len()+len(chunk) > maxPayload {
			flush()
		}
		payload.WriteString(chunk)
	}
	flush()
	return strings.Join(words, " ")
}

// tokenNeedsEncoding reports whether token cannot be emitted as a literal
// header word: non-ASCII text needs RFC 2047 encoding, and an ASCII token
// longer than one encoded word's payload must be encoded and split so no
// header line exceeds the RFC 5322 hard limit.
func tokenNeedsEncoding(token string) bool {
	if token == "" {
		return false
	}
	const prefix = "=?utf-8?q?"
	const suffix = "?="
	maxLiteral := encodedWordMaxLength - len(prefix) - len(suffix)
	if len(token) > maxLiteral {
		return true
	}
	for _, r := range token {
		if r > 127 || r == '=' || r == '_' || r == '?' {
			return true
		}
	}
	return false
}

// qEncodeRune renders one rune as quoted-printable payload for an RFC 2047
// encoded word. ASCII letters keep their form; space becomes an underscore;
// every other byte is emitted as =HH using the rune's UTF-8 encoding.
func qEncodeRune(r rune) string {
	// RFC 2047 q-encoding leaves printable ASCII other than "=", "_" and
	// "?" unencoded; underscore represents space.
	if r == ' ' {
		return "_"
	}
	if r >= 33 && r <= 126 && r != '=' && r != '_' && r != '?' {
		return string(r)
	}
	var encoded strings.Builder
	for _, b := range []byte(string(r)) {
		fmt.Fprintf(&encoded, "=%02X", b)
	}
	return encoded.String()
}

// maxHeaderLineLength is the line length RFC 5322 recommends. Header values
// built by encodeHeaderText keep every word short enough to fold here, so no
// line approaches the RFC's 998-character hard limit.
const maxHeaderLineLength = 78

// writeHeader writes one header, folding the value at spaces so no line is
// longer than maxHeaderLineLength unless a single word already is. Receivers
// unfold CRLF followed by white space back to the single space, so the value
// is unchanged.
func writeHeader(sb *strings.Builder, name, value string) {
	sb.WriteString(name)
	sb.WriteString(": ")
	lineLength := len(name) + 2
	for i, word := range strings.Split(value, " ") {
		if i > 0 {
			if lineLength+1+len(word) > maxHeaderLineLength {
				sb.WriteString("\r\n ")
				lineLength = 1
			} else {
				sb.WriteByte(' ')
				lineLength++
			}
		}
		sb.WriteString(word)
		lineLength += len(word)
	}
	sb.WriteString("\r\n")
}

func sanitizeEmailHeaderValue(value string) string {
	value = strings.NewReplacer("\r", " ", "\n", " ").Replace(value)
	return strings.Join(strings.Fields(value), " ")
}

func sanitizeEmailHeaderValues(values []string) []string {
	sanitized := make([]string, 0, len(values))
	for _, value := range values {
		sanitized = append(sanitized, sanitizeEmailHeaderValue(value))
	}
	return sanitized
}

// GetAllRecipients returns all recipients (To, Cc, Bcc) as a single slice.
func (m *Message) GetAllRecipients() []string {
	var recipients []string
	recipients = append(recipients, m.To...)
	recipients = append(recipients, m.Cc...)
	recipients = append(recipients, m.Bcc...)
	return recipients
}
