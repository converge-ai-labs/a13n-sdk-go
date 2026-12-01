package webhooks_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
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
