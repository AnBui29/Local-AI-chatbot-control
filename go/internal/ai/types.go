package ai

// Shared result/error types. These used to live in client.go (the removed
// loopback HTTP client for the Python AI service) and are kept here because the
// aiworker persists *ReplyResult and inspects *Error.

import "fmt"

// Error carries a structured AI failure (provider or gateway).
type Error struct {
	Status    int
	Code      string
	Message   string
	Retryable bool
}

func (e *Error) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("AI error %d", e.Status)
}

// ReplyResult is the reply decision the aiworker persists.
type ReplyResult struct {
	OK        bool
	Result    map[string]any
	Provider  string
	LatencyMS int
	ErrorCode string
	Message   string
	Retryable bool
	Status    int
}
