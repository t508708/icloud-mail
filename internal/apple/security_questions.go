package apple

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"golang.org/x/net/html"
)

const (
	minSecurityQuestions        = 1
	maxSecurityQuestions        = 3
	securityQuestionsVerifyPath = accountAuth + "/verify/questions"
)

var (
	ErrSecurityQuestionsPaused  = errors.New("security_questions_paused")
	ErrSecurityQuestionsInvalid = errors.New("invalid security questions payload")
)

// SecurityQuestion represents one Apple security question extracted from boot_args.
type SecurityQuestion struct {
	ID       string `json:"id"`
	Question string `json:"question"`
}

// SecurityQuestionsVerification carries the explicit session, parsed questions,
// and caller-supplied answers map for a single, zero-retry verification attempt.
type SecurityQuestionsVerification struct {
	Session   AccountSession
	Questions []SecurityQuestion
	Answers   map[string]string
}

// Stop before either the trusted-device challenge or phone repair starts.
func securityQuestionsRequired(status int, body []byte) bool {
	if status != http.StatusConflict && status != http.StatusPreconditionFailed {
		return false
	}
	var response struct {
		AuthType string `json:"authType"`
	}
	return json.Unmarshal(body, &response) == nil && strings.EqualFold(strings.TrimSpace(response.AuthType), "sa")
}

// ParseSecurityQuestionsBootArgs extracts Apple security questions from an HTML
// boot_args script tag (or direct boot_args JSON payload). It strictly enforces
// 1..3 questions with non-empty, unique question IDs.
func ParseSecurityQuestionsBootArgs(body []byte) ([]SecurityQuestion, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return nil, ErrSecurityQuestionsInvalid
	}

	candidates := make([]json.RawMessage, 0, 2)
	if trimmed[0] == '{' {
		candidates = append(candidates, trimmed)
	} else {
		z := html.NewTokenizer(bytes.NewReader(trimmed))
		for {
			tt := z.Next()
			if tt == html.ErrorToken {
				break
			}
			if tt != html.StartTagToken {
				continue
			}
			tok := z.Token()
			if tok.Data != "script" {
				continue
			}
			id, class, mime := "", "", ""
			for _, attr := range tok.Attr {
				switch attr.Key {
				case "id":
					id = strings.TrimSpace(attr.Val)
				case "class":
					class = attr.Val
				case "type":
					mime = strings.ToLower(strings.TrimSpace(attr.Val))
				}
			}
			isBootClass := false
			for _, part := range strings.Fields(class) {
				if part == "boot_args" {
					isBootClass = true
					break
				}
			}
			if id != "boot_args" && !isBootClass {
				continue
			}
			if mime != "" && mime != "application/json" {
				continue
			}
			if z.Next() != html.TextToken {
				continue
			}
			raw := bytes.TrimSpace(append([]byte(nil), z.Text()...))
			if len(raw) > 0 {
				candidates = append(candidates, raw)
			}
		}
	}

	if len(candidates) == 0 {
		return nil, ErrSecurityQuestionsInvalid
	}

	for _, raw := range candidates {
		questions, found, err := decodeSecurityQuestionsPayload(raw)
		if !found {
			continue
		}
		if err != nil {
			return nil, err
		}
		return questions, nil
	}
	return nil, ErrSecurityQuestionsInvalid
}

func decodeSecurityQuestionsPayload(raw json.RawMessage) ([]SecurityQuestion, bool, error) {
	var root map[string]json.RawMessage
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, true, ErrSecurityQuestionsInvalid
	}

	listRaw, ok := findSecurityQuestionArray(root)
	if !ok {
		return nil, false, nil
	}

	var entries []struct {
		ID       json.RawMessage `json:"id"`
		Question string          `json:"question"`
		Text     string          `json:"text"`
		Label    string          `json:"label"`
	}
	if err := json.Unmarshal(listRaw, &entries); err != nil {
		return nil, true, ErrSecurityQuestionsInvalid
	}
	if len(entries) < minSecurityQuestions || len(entries) > maxSecurityQuestions {
		return nil, true, ErrSecurityQuestionsInvalid
	}

	seen := make(map[string]struct{}, len(entries))
	result := make([]SecurityQuestion, 0, len(entries))
	for _, entry := range entries {
		id := decodeJSONStringOrInt(entry.ID)
		if id == "" {
			return nil, true, ErrSecurityQuestionsInvalid
		}
		if _, dup := seen[id]; dup {
			return nil, true, ErrSecurityQuestionsInvalid
		}
		seen[id] = struct{}{}

		text := strings.TrimSpace(entry.Question)
		if text == "" {
			text = strings.TrimSpace(entry.Text)
		}
		if text == "" {
			text = strings.TrimSpace(entry.Label)
		}
		if text == "" {
			return nil, true, ErrSecurityQuestionsInvalid
		}
		result = append(result, SecurityQuestion{
			ID:       id,
			Question: text,
		})
	}
	return result, true, nil
}

func findSecurityQuestionArray(root map[string]json.RawMessage) (json.RawMessage, bool) {
	for _, key := range []string{"questions", "securityQuestions"} {
		if raw, exists := root[key]; exists && len(bytes.TrimSpace(raw)) > 0 {
			return raw, true
		}
	}
	for _, containerKey := range []string{"direct", "sa", "securityQuestions", "challenge"} {
		subRaw, exists := root[containerKey]
		if !exists {
			continue
		}
		var sub map[string]json.RawMessage
		if json.Unmarshal(subRaw, &sub) != nil {
			continue
		}
		if found, ok := findSecurityQuestionArray(sub); ok {
			return found, true
		}
	}
	return nil, false
}

// VerifySecurityQuestionsOnce submits one zero-retry verification request to
// POST /appleauth/auth/verify/questions only when the caller provides a
// complete, exact match for every question ID (1..3 questions). Missing or
// mismatched answers or upstream rejection statuses (400/401/409/412/423/429)
// immediately return ErrSecurityQuestionsPaused to prevent account lockout.
func VerifySecurityQuestionsOnce(ctx context.Context, client *Client, answers SecurityQuestionsVerification) (AccountSession, error) {
	s := answers.Session
	if client == nil {
		return s, ErrSecurityQuestionsPaused
	}
	if len(answers.Questions) < minSecurityQuestions || len(answers.Questions) > maxSecurityQuestions {
		return s, ErrSecurityQuestionsPaused
	}
	if len(answers.Answers) != len(answers.Questions) {
		return s, ErrSecurityQuestionsPaused
	}
	if strings.TrimSpace(s.SCNT) == "" {
		return s, ErrSecurityQuestionsPaused
	}

	type questionAnswer struct {
		ID     string `json:"id"`
		Answer string `json:"answer"`
	}
	seen := make(map[string]struct{}, len(answers.Questions))
	submitted := make([]questionAnswer, 0, len(answers.Questions))
	for _, q := range answers.Questions {
		id := strings.TrimSpace(q.ID)
		if id == "" {
			return s, ErrSecurityQuestionsPaused
		}
		if _, dup := seen[id]; dup {
			return s, ErrSecurityQuestionsPaused
		}
		seen[id] = struct{}{}

		rawAnswer, ok := answers.Answers[id]
		if !ok {
			return s, ErrSecurityQuestionsPaused
		}
		cleanAnswer := strings.TrimSpace(rawAnswer)
		if cleanAnswer == "" {
			return s, ErrSecurityQuestionsPaused
		}
		submitted = append(submitted, questionAnswer{
			ID:     id,
			Answer: cleanAnswer,
		})
	}
	defer func() {
		for i := range submitted {
			submitted[i].Answer = ""
		}
	}()

	payload := map[string]any{"questions": submitted}
	r, err := client.accountCall(ctx, &s, http.MethodPost, securityQuestionsVerifyPath, payload, accountHeaders(s, true), false)
	if err != nil {
		switch r.status {
		case http.StatusBadRequest,
			http.StatusUnauthorized,
			http.StatusConflict,
			http.StatusPreconditionFailed,
			http.StatusLocked,
			http.StatusTooManyRequests:
			return s, ErrSecurityQuestionsPaused
		}
		return s, err
	}
	return s, nil
}
