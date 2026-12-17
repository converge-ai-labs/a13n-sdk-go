package webhooks_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/converge-ai-labs/a13n-sdk-go/webhooks"
)

func TestUnwrapRotationRawBodyAndReplayWindow(t *testing.T) {
	now := time.Unix(1796100000, 0)
	ts := strconv.FormatInt(now.Unix(), 10)
	key := []byte("fixture-signing-key")
	secret := "whsec_" + base64.StdEncoding.EncodeToString(key)
	body := []byte(`{"id":"event","workspace_id":"ws","type":"run.completed","occurred_at":"2026-12-01T00:00:00Z","run":{"id":"run"}}`)
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(append([]byte("delivery."+ts+"."), body...))
	headers := http.Header{}
	headers.Set("webhook-id", "delivery")
	headers.Set("webhook-timestamp", ts)
	headers.Set("webhook-signature", "v2,ignored v1,invalid v1,"+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
	event, err := webhooks.Unwrap(body, headers, secret, webhooks.WithClock(func() time.Time { return now }))
	if err != nil || event.DeliveryID != "delivery" || event.Run == nil || event.Run.ID != "run" {
		t.Fatalf("event: %v (%v)", event, err)
	}
	_, err = webhooks.Unwrap(append(body, ' '), headers, secret, webhooks.WithClock(func() time.Time { return now }))
	if !errors.Is(err, webhooks.ErrInvalidSignature) {
		t.Fatalf("modified body accepted: %v", err)
	}
	for _, offset := range []time.Duration{-301 * time.Second, 301 * time.Second} {
		_, err := webhooks.Unwrap(body, headers, secret, webhooks.WithClock(func() time.Time { return now.Add(offset) }))
		if !errors.Is(err, webhooks.ErrTimestamp) {
			t.Fatalf("stale or future timestamp accepted: %v", err)
		}
	}
}

func TestUnwrapBudgetAlerts(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	timestamp := strconv.FormatInt(now.Unix(), 10)
	key := []byte("budget-delivery-test")
	secret := "whsec_" + base64.StdEncoding.EncodeToString(key)
	for _, test := range []struct {
		kind      webhooks.Type
		alert     string
		threshold int
		observed  string
	}{
		{webhooks.TypeBudgetWarning, "warning", 80, "8.50"},
		{webhooks.TypeBudgetExceeded, "exceeded", 100, "10.50"},
	} {
		t.Run(string(test.kind), func(t *testing.T) {
			body := []byte(fmt.Sprintf(`{"id":"dlv_budget","type":%q,"occurred_at":"2026-12-17T12:00:00Z","workspace_id":"ws_main","budget":{"id":"bgt_policy","scope":"workspace","agent_id":null,"principal_id":null,"metric":"usd","mode":"notify","period":"month","timezone":"UTC","reset_day":1,"reset_hour":0},"alert":{"id":"bal_event","kind":%q,"period_start":"2026-12-01T00:00:00Z","period_end":"2027-01-01T00:00:00Z","threshold_percent":%d,"limit_amount":"10.00","observed_amount":%q,"unpriced_requests":0}}`, test.kind, test.alert, test.threshold, test.observed))
			mac := hmac.New(sha256.New, key)
			_, _ = mac.Write(append([]byte("dlv_budget."+timestamp+"."), body...))
			headers := http.Header{}
			headers.Set("webhook-id", "dlv_budget")
			headers.Set("webhook-timestamp", timestamp)
			headers.Set("webhook-signature", "v1,"+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
			event, err := webhooks.Unwrap(body, headers, secret, webhooks.WithClock(func() time.Time { return now }))
			if err != nil || event.Type != test.kind || event.DeliveryID != "dlv_budget" || string(event.Raw) != string(body) {
				t.Fatalf("budget event: %+v (%v)", event, err)
			}
			budget := event.Budget
			if budget == nil || budget.ID != "bgt_policy" || budget.Scope != "workspace" || budget.Metric != "usd" || budget.AgentID != nil || budget.PrincipalID != nil || budget.ResetDay == nil || *budget.ResetDay != 1 || budget.ResetHour != 0 {
				t.Fatalf("budget snapshot: %+v", budget)
			}
			alert := event.Alert
			if alert == nil || alert.ID != "bal_event" || alert.Kind != test.alert || alert.ThresholdPercent != test.threshold || alert.LimitAmount != "10.00" || alert.ObservedAmount != test.observed || alert.PeriodStart.Day() != 1 || alert.PeriodEnd.Year() != 2027 {
				t.Fatalf("budget alert: %+v", alert)
			}
		})
	}
}

func TestUnwrapRejectsMalformedKnownBudgetAlerts(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	ts := strconv.FormatInt(now.Unix(), 10)
	key := []byte("budget-event-validation-test")
	secret := "whsec_" + base64.StdEncoding.EncodeToString(key)
	for _, tc := range []struct {
		name, body string
		wantErr    error
	}{
		{"missing budget and alert", `{"id":"dlv","type":"budget.warning"}`, webhooks.ErrInvalidPayload},
		{"missing budget", `{"id":"dlv","type":"budget.warning","alert":{"id":"bal","kind":"warning"}}`, webhooks.ErrInvalidPayload},
		{"missing alert", `{"id":"dlv","type":"budget.exceeded","budget":{"id":"bgt"}}`, webhooks.ErrInvalidPayload},
		{"empty budget id", `{"id":"dlv","type":"budget.warning","budget":{"id":""},"alert":{"id":"bal","kind":"warning"}}`, webhooks.ErrInvalidPayload},
		{"empty alert id", `{"id":"dlv","type":"budget.exceeded","budget":{"id":"bgt"},"alert":{"id":"","kind":"exceeded"}}`, webhooks.ErrInvalidPayload},
		{"wrong exceeded kind", `{"id":"dlv","type":"budget.exceeded","budget":{"id":"bgt"},"alert":{"id":"bal","kind":"warning"}}`, webhooks.ErrInvalidPayload},
		{"wrong warning kind", `{"id":"dlv","type":"budget.warning","budget":{"id":"bgt"},"alert":{"id":"bal","kind":"exceeded"}}`, webhooks.ErrInvalidPayload},
		{"future budget type", `{"id":"dlv","type":"budget.future"}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mac := hmac.New(sha256.New, key)
			_, _ = mac.Write([]byte("dlv." + ts + "." + tc.body))
			headers := http.Header{}
			headers.Set("Webhook-Id", "dlv")
			headers.Set("Webhook-Timestamp", ts)
			headers.Set("Webhook-Signature", "v1,"+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
			got, err := webhooks.Unwrap([]byte(tc.body), headers, secret, webhooks.WithClock(func() time.Time { return now }))
			if !errors.Is(err, tc.wantErr) || (got == nil) != (tc.wantErr != nil) {
				t.Fatalf("got event %+v, error %v; want error %v", got, err, tc.wantErr)
			}
		})
	}
}
