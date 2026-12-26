package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/net/html"
	"icloud-api/internal/domain"
	mailutil "icloud-api/internal/mail"
)

func inboxSearchMetadata(message domain.ArchivedMessage) string {
	parts := []string{message.Subject}
	if strings.TrimSpace(message.Subject) == "" {
		parts = append(parts, "(无主题)")
	}
	for _, group := range [][]domain.MailAddress{message.From, message.To, message.CC} {
		for _, address := range group {
			parts = append(parts, address.Name, address.Email)
		}
	}
	for _, address := range message.From {
		shown := address.SenderDisplayEmail()
		parts = append(parts, shown)
		if at := strings.LastIndexByte(shown, '@'); at >= 0 {
			parts = append(parts, strings.TrimSuffix(shown[at+1:], "."))
		}
	}
	return sanitizePostgresText(strings.ToLower(strings.Join(parts, "\n")))
}

func inboxSearchBody(message domain.ArchivedMessage) (string, bool) {
	parts := []string{strings.Join(strings.Fields(message.TextBody), " ")}
	var visible strings.Builder
	z := html.NewTokenizer(strings.NewReader(message.HTMLBody))
	var skipped string
	depth := 0
	for {
		token := z.Next()
		if token == html.ErrorToken {
			break
		}
		if token == html.StartTagToken || token == html.EndTagToken || token == html.SelfClosingTagToken {
			name, attrs := z.TagName()
			tag := string(name)
			if tag == "noscript" {
				z.NextIsNotRawText()
			}
			if depth > 0 {
				if skipped == "head" && tag == "body" && token != html.EndTagToken {
					skipped, depth = "", 0
				} else {
					if tag == skipped {
						if token == html.EndTagToken {
							depth--
						} else {
							depth++
						}
					}
					continue
				}
			}
			if token != html.EndTagToken {
				hidden := inboxSearchHiddenHTML(z, attrs)
				switch tag {
				case "head", "iframe", "noembed", "noframes", "plaintext", "script", "style", "template", "textarea", "title", "xmp":
					hidden = true
				}
				if hidden {
					switch tag {
					case "area", "base", "br", "col", "embed", "hr", "img", "input", "link", "meta", "param", "source", "track", "wbr":
					default:
						skipped, depth = tag, 1
					}
					continue
				}
			}
			switch tag {
			case "address", "article", "aside", "blockquote", "body", "br", "caption", "center", "dd", "details", "dialog", "dir", "div", "dl", "dt", "fieldset", "figcaption", "figure", "footer", "form", "h1", "h2", "h3", "h4", "h5", "h6", "header", "hgroup", "hr", "html", "legend", "li", "main", "menu", "nav", "ol", "optgroup", "option", "p", "pre", "section", "summary", "table", "tbody", "tfoot", "thead", "tr", "ul", "td", "th":
				visible.WriteByte(' ')
			}
		}
		if token == html.TextToken && depth == 0 {
			visible.Write(z.Text())
		}
	}
	parts = append(parts, strings.Join(strings.Fields(visible.String()), " "))
	body := sanitizePostgresText(strings.ToLower(strings.Join(parts, "\n")))
	bodyTruncated := len(body) > 16<<10
	if len(body) > 16<<10 {
		body = body[:16<<10]
		for !utf8.ValidString(body) {
			body = body[:len(body)-1]
		}
	}
	// Keep codes and names even when the body consumes its complete budget.
	parts = []string{body, message.OTP, mailutil.ExtractOTP(message.Subject, message.TextBody, message.HTMLBody)}
	if bodyTruncated {
		parts = append(parts, "[body truncated]")
	}
	for _, attachment := range message.Attachments {
		name := strings.TrimSpace(attachment.Filename)
		if name == "" {
			name = "未命名附件"
		}
		parts = append(parts, name, strings.NewReplacer("/", " · ", "\\", " · ").Replace(name))
	}
	suffix := sanitizePostgresText(strings.ToLower(strings.Join(parts[1:], "\n")))
	suffix = truncateInboxSearchText(suffix, (16<<10)-1)
	body = truncateInboxSearchText(body, (16<<10)-1-len(suffix))
	return body + "\n" + suffix, len(message.Attachments) > 0
}

func inboxSearchHiddenHTML(z *html.Tokenizer, attrs bool) bool {
	hidden := false
	for attrs {
		key, value, more := z.TagAttr()
		switch string(key) {
		case "hidden":
			hidden = true
		case "aria-hidden":
			hidden = hidden || strings.EqualFold(strings.TrimSpace(string(value)), "true")
		case "style":
			for declaration := range strings.SplitSeq(string(value), ";") {
				property, value, ok := strings.Cut(declaration, ":")
				if !ok {
					continue
				}
				property = strings.ToLower(strings.TrimSpace(property))
				value = strings.TrimSpace(strings.TrimSuffix(strings.ToLower(strings.TrimSpace(value)), "!important"))
				hidden = hidden || (property == "display" && value == "none") || (property == "visibility" && (value == "hidden" || value == "collapse")) || (property == "content-visibility" && value == "hidden") || (property == "mso-hide" && value == "all") || (property == "opacity" && value == "0")
			}
		}
		attrs = more
	}
	return hidden
}

func truncateInboxSearchText(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	text = text[:limit]
	for !utf8.ValidString(text) {
		text = text[:len(text)-1]
	}
	return text
}

// MIME decoding shares the inbox preview budgets and never loads attachment payloads.
func (s *Store) inboxSearchProjection(message domain.ArchivedMessage, contentPath string) (string, string, bool) {
	metadata, body, attachments, _ := s.readInboxSearchProjection(message, contentPath)
	return metadata, body, attachments
}

type ioErrTrackingReader struct {
	r   io.Reader
	err error
}

func (t *ioErrTrackingReader) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) && t.err == nil {
		t.err = err
	}
	return n, err
}

func (s *Store) readInboxSearchProjection(message domain.ArchivedMessage, contentPath string) (string, string, bool, error) {
	var reader io.Reader
	var tracker *ioErrTrackingReader
	var file *os.File
	size := message.RawSize
	if len(message.RawMIME) > 0 {
		reader, size = bytes.NewReader(message.RawMIME), int64(len(message.RawMIME))
	} else if message.TextBody == "" && message.HTMLBody == "" && len(message.Attachments) == 0 && contentPath != "" {
		if path, ok := s.safeArchivePath(contentPath); ok {
			var err error
			file, err = os.Open(path)
			if err != nil {
				return "", "", false, err
			}
			if file != nil {
				defer file.Close()
				info, err := file.Stat()
				if err != nil {
					return "", "", false, err
				}
				if info.Mode().IsRegular() {
					tracker = &ioErrTrackingReader{r: file}
					reader, size = tracker, info.Size()
				}
			}
		}
		// Invalid/unparseable archive paths fall through to metadata-only projection
		// so a permanently malformed row cannot stall BackfillInboxSearch forever.
	}
	return projectInboxSearchFromReader(message, reader, size, tracker)
}

func projectInboxSearchFromReader(message domain.ArchivedMessage, reader io.Reader, size int64, tracker *ioErrTrackingReader) (string, string, bool, error) {
	if reader != nil {
		if parsed, err := mailutil.ParseMIMEPreview(reader, size, 512<<10); err == nil {
			if parsed.Subject != "" {
				message.Subject = parsed.Subject
			}
			if len(parsed.From) > 0 {
				message.From = parsed.From
			}
			if len(parsed.To) > 0 {
				message.To = parsed.To
			}
			if len(parsed.CC) > 0 {
				message.CC = parsed.CC
			}
			message.TextBody, message.HTMLBody, message.Attachments = parsed.TextBody, parsed.HTMLBody, parsed.Attachments
			if message.OTP == "" {
				message.OTP = parsed.ExtractedOTP
			}
		} else if tracker != nil && tracker.err != nil {
			// Transient file I/O failure while reading the archive: propagate so
			// BackfillInboxSearch pauses and retries without falsely marking missing.
			return "", "", false, tracker.err
		}
		// Permanent MIME parse failure (corrupt headers, unknown charset, missing
		// multipart boundary) degrades gracefully to metadata-only projection.
	}
	body, attachments := inboxSearchBody(message)
	return inboxSearchMetadata(message), body, attachments, nil
}

// BackfillInboxSearch upgrades old rows in bounded batches, after the archive directory is available.
func (s *Store) BackfillInboxSearch(ctx context.Context) error {
	if s.mailArchiveDir == "" {
		return nil
	}
	var after int64
	unresolved := false
	for {
		rows, err := s.queryContext(ctx, `SELECT id, subject, from_json, to_json, cc_json, content_path, content_version, synced_at FROM archived_messages WHERE (search_version = 0 OR search_text = '') AND id > ? ORDER BY id LIMIT 64`, after)
		if err != nil {
			return err
		}
		type candidate struct {
			id, version, synced int64
			message             domain.ArchivedMessage
			path                string
		}
		batch := []candidate{}
		for rows.Next() {
			var item candidate
			var from, to, cc string
			if err = rows.Scan(&item.id, &item.message.Subject, &from, &to, &cc, &item.path, &item.version, &item.synced); err != nil {
				break
			}
			if err = decodeInboxSearchAddresses(&item.message, from, to, cc); err != nil {
				break
			}
			batch = append(batch, item)
		}
		if err == nil {
			err = rows.Err()
		}
		rows.Close()
		if err != nil {
			return err
		}
		if len(batch) == 0 {
			if !unresolved {
				return nil
			}
			if err := inboxSearchPause(ctx, 5*time.Minute); err != nil {
				return err
			}
			after, unresolved = 0, false
			continue
		}
		for _, item := range batch {
			if err := ctx.Err(); err != nil {
				return err
			}
			after = item.id
			metadata, body, attachments, readErr := s.readInboxSearchProjection(item.message, item.path)
			if readErr != nil {
				if errors.Is(readErr, os.ErrNotExist) {
					if _, markErr := s.execContext(ctx, `UPDATE archived_messages
						SET search_text=?, search_body='', search_has_attachment=FALSE,
						search_version=1, content_path='', content_state='missing'
						WHERE id=? AND (search_version=0 OR search_text='')
						  AND content_version=? AND synced_at=? AND content_path=?`,
						inboxSearchMetadata(item.message), item.id, item.version, item.synced, item.path); markErr != nil {
						return markErr
					}
					continue
				}
				return fmt.Errorf("project archived message %d: %w", item.id, readErr)
			}
			result, err := s.execContext(ctx, `UPDATE archived_messages SET search_text=?, search_body=?, search_has_attachment=?, search_version=1 WHERE id=? AND (search_version=0 OR search_text='') AND content_version=? AND synced_at=? AND content_path=?`, metadata, body, attachments, item.id, item.version, item.synced, item.path)
			if err != nil {
				return err
			}
			if changed, err := result.RowsAffected(); err != nil {
				return err
			} else if changed == 0 {
				unresolved = true
			}
			after = item.id
		}
		if err := inboxSearchPause(ctx, 25*time.Millisecond); err != nil {
			return err
		}
	}
}

func inboxSearchPause(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
