// Package webhooks verifies Standard Webhooks deliveries from a13n Service.
package webhooks

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

var (
	ErrInvalidSecret    = errors.New("a13n webhooks: invalid whsec_ signing secret")
	ErrInvalidSignature = errors.New("a13n webhooks: invalid signature or headers")
	ErrTimestamp        = errors.New("a13n webhooks: timestamp is outside the replay window")
	ErrInvalidPayload   = errors.New("a13n webhooks: invalid event payload")
)

type Type string

const (
	TypeBudgetWarning               Type = "budget.warning"
	TypeBudgetExceeded              Type = "budget.exceeded"
	TypeScheduleOccurrenceSubmitted Type = "schedule_occurrence.submitted"
	TypeScheduleOccurrenceSkipped   Type = "schedule_occurrence.skipped"
	TypeScheduleOccurrenceFailed    Type = "schedule_occurrence.failed"
	TypeScheduleOccurrenceCancelled Type = "schedule_occurrence.cancelled"
	TypeScheduleOccurrenceCompleted Type = "schedule_occurrence.completed"
)

type Event struct {
	DeliveryID  string          `json:"-"`
	ID          string          `json:"id"`
	Type        Type            `json:"type"`
	OccurredAt  time.Time       `json:"occurred_at"`
	WorkspaceID string          `json:"workspace_id"`
	Run         *Run            `json:"run,omitempty"`
	Attempt     *Attempt        `json:"attempt,omitempty"`
	Schedule    *Schedule       `json:"schedule,omitempty"`
	Occurrence  *Occurrence     `json:"occurrence,omitempty"`
	Budget      *Budget         `json:"budget,omitempty"`
	Alert       *BudgetAlert    `json:"alert,omitempty"`
	Raw         json.RawMessage `json:"-"`
}

type Run struct {
	ID              string          `json:"id"`
	SessionID       string          `json:"session_id"`
	ThreadID        string          `json:"thread_id"`
	AgentID         string          `json:"agent_id"`
	AgentRevisionID *string         `json:"agent_revision_id"`
	Status          string          `json:"status"`
	Trigger         string          `json:"trigger"`
	WaitReason      *string         `json:"wait_reason"`
	Failure         *Failure        `json:"failure"`
	ScheduleOrigin  *ScheduleOrigin `json:"schedule_origin"`
}
type Failure struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}
type ScheduleOrigin struct {
	ScheduleID   string `json:"schedule_id"`
	OccurrenceID string `json:"occurrence_id"`
}
type Attempt struct {
	ID          string   `json:"id"`
	Number      int      `json:"number"`
	Status      string   `json:"status"`
	StartReason string   `json:"start_reason"`
	YieldReason *string  `json:"yield_reason"`
	Failure     *Failure `json:"failure"`
}
type Schedule struct {
	ID          string  `json:"id"`
	SessionID   string  `json:"session_id"`
	AgentID     string  `json:"agent_id"`
	Name        string  `json:"name"`
	State       string  `json:"state"`
	PauseReason *string `json:"pause_reason"`
	Version     int64   `json:"version"`
}

// Occurrence is the Service OccurrenceSummary delivered with schedule occurrence events.
type Occurrence struct {
	AppID            *string              `json:"app_id"`
	ID               string               `json:"id"`
	ScheduleID       string               `json:"schedule_id"`
	SessionID        string               `json:"session_id"`
	Trigger          string               `json:"trigger"`
	ScheduledAt      *time.Time           `json:"scheduled_at"`
	CoveredFromAt    *time.Time           `json:"covered_from_at"`
	ScheduleVersion  int                  `json:"schedule_version"`
	Status           string               `json:"status"`
	Reason           *string              `json:"reason"`
	ThreadID         *string              `json:"thread_id"`
	EntryID          *string              `json:"entry_id"`
	DispatchAttempts int                  `json:"dispatch_attempts"`
	NextAttemptAt    *time.Time           `json:"next_attempt_at"`
	DeadlineAt       time.Time            `json:"deadline_at"`
	LastError        *string              `json:"last_error"`
	Version          int64                `json:"version"`
	CreatedAt        time.Time            `json:"created_at"`
	UpdatedAt        time.Time            `json:"updated_at"`
	FinishedAt       *time.Time           `json:"finished_at"`
	CompletedAt      *time.Time           `json:"completed_at"`
	CompletionRunID  *string              `json:"completion_run_id"`
	ExecutionOutcome *string              `json:"execution_outcome"`
	Execution        *OccurrenceExecution `json:"execution,omitempty"`
}

// OccurrenceExecution holds observations when supplied with an occurrence.
type OccurrenceExecution struct {
	InitialEntryStatus *string     `json:"initial_entry_status"`
	InitialRun         *InitialRun `json:"initial_run"`
	HasUnfinishedWork  bool        `json:"has_unfinished_work"`
	ObservedAt         time.Time   `json:"observed_at"`
}

// InitialRun identifies the Run that first consumed an occurrence's inbox entry.
type InitialRun struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

// Budget identifies the policy and schedule that produced a budget alert.
type Budget struct {
	ID          string  `json:"id"`
	Scope       string  `json:"scope"`
	AgentID     *string `json:"agent_id"`
	PrincipalID *string `json:"principal_id"`
	Metric      string  `json:"metric"`
	Mode        string  `json:"mode"`
	Period      string  `json:"period"`
	Timezone    string  `json:"timezone"`
	ResetDay    *int    `json:"reset_day"`
	ResetHour   int     `json:"reset_hour"`
}

// BudgetAlert reports the crossed threshold and the usage in that period.
// Amounts retain their decimal-string representation.
type BudgetAlert struct {
	ID               string    `json:"id"`
	Kind             string    `json:"kind"`
	PeriodStart      time.Time `json:"period_start"`
	PeriodEnd        time.Time `json:"period_end"`
	ThresholdPercent int       `json:"threshold_percent"`
	LimitAmount      string    `json:"limit_amount"`
	ObservedAmount   string    `json:"observed_amount"`
	UnpricedRequests int64     `json:"unpriced_requests"`
}

type config struct {
	now       func() time.Time
	tolerance time.Duration
}
type Option func(*config)

// WithClock sets the time source for deterministic verification.
func WithClock(clock func() time.Time) Option { return func(c *config) { c.now = clock } }

// WithTolerance sets the allowed skew (default five minutes).
func WithTolerance(tolerance time.Duration) Option {
	return func(c *config) { c.tolerance = tolerance }
}

// Unwrap verifies the original HTTP body and returns the typed event. Use
// DeliveryID as a persistent deduplication key when handling deliveries.
func Unwrap(rawBody []byte, headers http.Header, secret string, opts ...Option) (*Event, error) {
	cfg := config{now: time.Now, tolerance: 5 * time.Minute}
	for _, apply := range opts {
		apply(&cfg)
	}
	if cfg.now == nil || cfg.tolerance < 0 {
		return nil, ErrTimestamp
	}
	encoded, ok := strings.CutPrefix(secret, "whsec_")
	if !ok {
		return nil, ErrInvalidSecret
	}
	key, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(key) == 0 {
		return nil, ErrInvalidSecret
	}
	id, ts := headers.Get("Webhook-Id"), headers.Get("Webhook-Timestamp")
	signatures := headers.Values("Webhook-Signature")
	if id == "" || ts == "" || len(signatures) == 0 {
		return nil, ErrInvalidSignature
	}
	seconds, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return nil, ErrTimestamp
	}
	skew := cfg.now().Sub(time.Unix(seconds, 0))
	if skew > cfg.tolerance || skew < -cfg.tolerance {
		return nil, ErrTimestamp
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(id + "." + ts + "."))
	_, _ = mac.Write(rawBody)
	expected := mac.Sum(nil)
	matched := 0
	for _, header := range signatures {
		for _, signature := range strings.Fields(header) {
			encoded, ok := strings.CutPrefix(signature, "v1,")
			if !ok {
				continue
			}
			decoded, err := base64.StdEncoding.DecodeString(encoded)
			if err == nil {
				matched |= subtle.ConstantTimeCompare(expected, decoded)
			}
		}
	}
	if matched == 0 {
		return nil, ErrInvalidSignature
	}
	var envelope struct {
		ID          string    `json:"id"`
		Type        Type      `json:"type"`
		OccurredAt  time.Time `json:"occurred_at"`
		WorkspaceID string    `json:"workspace_id"`
	}
	if json.Unmarshal(rawBody, &envelope) != nil || envelope.ID != id || envelope.Type == "" {
		return nil, ErrInvalidPayload
	}
	event := &Event{
		DeliveryID: id, ID: envelope.ID, Type: envelope.Type,
		OccurredAt: envelope.OccurredAt, WorkspaceID: envelope.WorkspaceID,
	}
	// Only interpret payload keys owned by this exact event type. Future
	// types may assign different meanings and shapes to the same keys.
	switch event.Type {
	case "run.accepted", "run.running", "run.waiting", "run.completed", "run.failed", "run.cancelled",
		"run_attempt.leased", "run_attempt.running", "run_attempt.succeeded", "run_attempt.yielded",
		"run_attempt.failed", "run_attempt.cancelled":
		var payload struct {
			Run     *Run     `json:"run"`
			Attempt *Attempt `json:"attempt"`
		}
		if json.Unmarshal(rawBody, &payload) != nil || payload.Run == nil || payload.Run.ID == "" {
			return nil, ErrInvalidPayload
		}
		if strings.HasPrefix(string(event.Type), "run_attempt.") && (payload.Attempt == nil || payload.Attempt.ID == "") {
			return nil, ErrInvalidPayload
		}
		event.Run, event.Attempt = payload.Run, payload.Attempt
	case "schedule.enabled", "schedule.paused", "schedule.completed", "schedule.archived":
		var payload struct {
			Schedule *Schedule `json:"schedule"`
		}
		if json.Unmarshal(rawBody, &payload) != nil || payload.Schedule == nil || payload.Schedule.ID == "" {
			return nil, ErrInvalidPayload
		}
		event.Schedule = payload.Schedule
	case TypeScheduleOccurrenceSubmitted, TypeScheduleOccurrenceSkipped, TypeScheduleOccurrenceFailed,
		TypeScheduleOccurrenceCancelled, TypeScheduleOccurrenceCompleted:
		var payload struct {
			Occurrence *Occurrence `json:"occurrence"`
		}
		if json.Unmarshal(rawBody, &payload) != nil || payload.Occurrence == nil || payload.Occurrence.ID == "" || payload.Occurrence.Status == "" {
			return nil, ErrInvalidPayload
		}
		event.Occurrence = payload.Occurrence
	case TypeBudgetWarning, TypeBudgetExceeded:
		var payload struct {
			Budget *Budget      `json:"budget"`
			Alert  *BudgetAlert `json:"alert"`
		}
		want := strings.TrimPrefix(string(event.Type), "budget.")
		if json.Unmarshal(rawBody, &payload) != nil || payload.Budget == nil || payload.Budget.ID == "" || payload.Alert == nil || payload.Alert.ID == "" || payload.Alert.Kind != want {
			return nil, ErrInvalidPayload
		}
		event.Budget, event.Alert = payload.Budget, payload.Alert
	}
	event.Raw = append([]byte(nil), rawBody...)
	return event, nil
}
