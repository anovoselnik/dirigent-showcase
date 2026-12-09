package agenthost

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

// A provider that rejects the request itself, such as an invalid output schema
// or an unknown model, rejects every retry of that request. Such a turn is
// reported apart from a failed process, with the provider's own explanation,
// so the task stops instead of retrying.
const maximumRequestRejection = 500

// RequestInvalid reports a request the provider refused as invalid.
func (e *ProviderFailure) RequestInvalid() bool { return e.Code == "request_invalid" }

var rejectionStatus = regexp.MustCompile(`(?i)(?:api error|status)[: ]+(4\d\d)\b`)

// rejectedRequest reads one provider error payload. It returns the provider's
// message when the payload says the request can never succeed: an
// invalid_request or not_found error, or HTTP 400, 404, 413 or 422. Limits and
// logins are classified before this, and server failures are not rejections.
func rejectedRequest(text string, status int) (string, bool) {
	var detail struct {
		Status int `json:"status"`
		Error  struct {
			Message string `json:"message"`
			Type    string `json:"type"`
		} `json:"error"`
	}
	if start := strings.Index(text, "{"); start >= 0 {
		_ = json.NewDecoder(strings.NewReader(text[start:])).Decode(&detail)
	}
	if status == 0 {
		status = detail.Status
	}
	if match := rejectionStatus.FindStringSubmatch(text); status == 0 && match != nil {
		status, _ = strconv.Atoi(match[1])
	}
	invalid := detail.Error.Type == "invalid_request_error" || detail.Error.Type == "not_found_error"
	switch status {
	case http.StatusBadRequest, http.StatusNotFound, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		invalid = true
	}
	if !invalid {
		return "", false
	}
	message := strings.TrimSpace(detail.Error.Message)
	if message == "" {
		message = strings.TrimSpace(text)
	}
	if status != 0 {
		message = "HTTP " + strconv.Itoa(status) + ": " + message
	}
	return strings.Join(strings.Fields(message), " "), true
}

// boundedRejection limits an already redacted rejection message.
func boundedRejection(message string) string {
	if runes := []rune(message); len(runes) > maximumRequestRejection {
		return string(runes[:maximumRequestRejection-1]) + "…"
	}
	return message
}

// rejection recognizes a refused request in one structured provider event.
// Tool output and plain text are never inspected: repositories print their own
// API errors.
func (e providerEvent) rejection(provider string, data []byte) (string, bool) {
	if provider == "claude" {
		var kind, result string
		_ = json.Unmarshal(e.Error, &kind)
		_ = json.Unmarshal(e.Result, &result)
		switch {
		case e.Type == "assistant" && kind == "invalid_request":
			return rejectedRequest(assistantText(provider, data), http.StatusBadRequest)
		case e.Type == "result" && e.IsError:
			return rejectedRequest(result, e.APIErrorStatus)
		}
		return "", false
	}
	message, ok := e.codexError()
	if !ok {
		return "", false
	}
	return rejectedRequest(message, 0)
}

// worked reports an event showing the agent got past its first request. A
// rejection after that, such as an overflowing context, may not repeat on a
// fresh attempt and stays an ordinary failure.
func (e providerEvent) worked(provider string) bool {
	if provider == "claude" {
		return e.Type == "assistant" && (len(e.Error) == 0 || string(e.Error) == "null")
	}
	return strings.HasPrefix(e.Type, "item.")
}
