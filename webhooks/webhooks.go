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
	TypeBudgetWarning  Type = "budget.warning"
	TypeBudgetExceeded Type = "budget.exceeded"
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
	Version     int     `json:"version"`
}
type Occurrence struct {
	ID         string  `json:"id"`
	ScheduleID string  `json:"schedule_id"`
	SessionID  string  `json:"session_id"`
	ThreadID   *string `json:"thread_id"`
	EntryID    *string `json:"entry_id"`
	RunID      *string `json:"run_id"`
	Status     string  `json:"status"`
	Reason     *string `json:"reason"`
	Version    int     `json:"version"`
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
	UnpricedRequests int       `json:"unpriced_requests"`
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
	var event Event
	if json.Unmarshal(rawBody, &event) != nil || event.ID == "" || event.Type == "" {
		return nil, ErrInvalidPayload
	}
	switch event.Type {
	case TypeBudgetWarning, TypeBudgetExceeded:
		want := strings.TrimPrefix(string(event.Type), "budget.")
		if event.Budget == nil || event.Budget.ID == "" || event.Alert == nil || event.Alert.ID == "" || event.Alert.Kind != want {
			return nil, ErrInvalidPayload
		}
	}
	event.DeliveryID = id
	event.Raw = append([]byte(nil), rawBody...)
	return &event, nil
}
