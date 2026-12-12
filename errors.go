package a13n

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
)

var (
	ErrBadRequest           = errors.New("bad request")
	ErrUnauthorized         = errors.New("unauthorized")
	ErrForbidden            = errors.New("forbidden")
	ErrNotFound             = errors.New("not found")
	ErrConflict             = errors.New("conflict")
	ErrPreconditionFailed   = errors.New("precondition failed")
	ErrUnprocessableEntity  = errors.New("unprocessable entity")
	ErrPreconditionRequired = errors.New("precondition required")
	ErrRateLimited          = errors.New("rate limited")
	ErrServer               = errors.New("service failed")
	ErrTransport            = errors.New("service transport failed")
	ErrProtocol             = errors.New("unexpected Service response")
)

// APIStatusError retains the Service error contract and request correlation.
type APIStatusError struct {
	StatusCode int
	Code       string
	Reason     string
	Message    string
	RequestID  string
	Details    map[string]json.RawMessage
	retryAfter string
}

// FieldIssue identifies one field rejected by Service request validation.
type FieldIssue struct {
	Field  string `json:"field"`
	Reason string `json:"reason"`
}

// FieldIssues returns the structured issues in details.fields, or nil when
// that detail is absent or is not a list of issues.
func (e *APIStatusError) FieldIssues() []FieldIssue {
	var issues []FieldIssue
	if json.Unmarshal(e.Details["fields"], &issues) != nil {
		return nil
	}
	return issues
}

func (e *APIStatusError) Error() string {
	message := fmt.Sprintf("a13n: HTTP %d", e.StatusCode)
	if e.Code != "" {
		message += " " + e.Code
	}
	if e.Reason != "" {
		message += " (" + e.Reason + ")"
	}
	if e.Message != "" {
		message += ": " + e.Message
	}
	if e.RequestID != "" {
		message += " [request_id=" + e.RequestID + "]"
	}
	if e.StatusCode == http.StatusPreconditionFailed {
		var tag string
		if json.Unmarshal(e.Details["current_etag"], &tag) == nil && tag != "" {
			message += " [current_etag=" + tag + "]"
		}
	}
	return message
}

func (e *APIStatusError) Is(target error) bool {
	switch e.StatusCode {
	case 400:
		return target == ErrBadRequest
	case 401:
		return target == ErrUnauthorized
	case 403:
		return target == ErrForbidden
	case 404:
		return target == ErrNotFound
	case 409:
		return target == ErrConflict
	case 412:
		return target == ErrPreconditionFailed
	case 422:
		return target == ErrUnprocessableEntity
	case 428:
		return target == ErrPreconditionRequired
	case 429:
		return target == ErrRateLimited
	}
	return e.StatusCode >= 500 && e.StatusCode <= 599 && target == ErrServer
}

// UnknownOutcomeError means a write was dispatched and its outcome could not
// be established. Replay only with the same key and body if the operation uses
// idempotency keys. Otherwise reconcile against an authoritative read.
type UnknownOutcomeError struct {
	Operation      string
	IdempotencyKey string
	StatusCode     int
	RequestID      string
	Cause          error
}

func (e *UnknownOutcomeError) Unwrap() error { return e.Cause }
func (e *UnknownOutcomeError) Error() string {
	message := fmt.Sprintf("a13n: outcome of %s is unknown: %v", e.Operation, e.Cause)
	if e.RequestID != "" {
		message += " [request_id=" + e.RequestID + "]"
	}
	if e.IdempotencyKey != "" {
		return message + " [idempotency_key=" + e.IdempotencyKey + "]; reconcile using the same key and payload"
	}
	return message + "; reconcile using a resource read before trying again"
}

// InboxEntryError reports a blocked, failed, or withdrawn entry. Run, when
// available, records assignment evidence only.
type InboxEntryError struct {
	Entry *InboxEntry
	Run   *Run
}

func (e *InboxEntryError) Error() string {
	if blocked, _ := e.Entry.BlockedByRunID.Get(); blocked != "" {
		return fmt.Sprintf("a13n: inbox entry %s is blocked by Run %s", e.Entry.ID, blocked)
	}
	return fmt.Sprintf("a13n: inbox entry %s is %s; it was not consumed", e.Entry.ID, e.Entry.Status)
}

// UnexpectedResponseError reports an invalid success representation.
type UnexpectedResponseError struct {
	StatusCode int
	RequestID  string
	Problem    string
}

func (e *UnexpectedResponseError) Error() string {
	return fmt.Sprintf("a13n: %s (HTTP %d, request_id=%q)", e.Problem, e.StatusCode, e.RequestID)
}
func (e *UnexpectedResponseError) Unwrap() error { return ErrProtocol }
