package apple

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

var ErrSecurityQuestionsPaused = errors.New("security_questions_paused")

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
