package a13n_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	a13n "github.com/converge-ai-labs/a13n-sdk-go"
)

func TestWideIntegerWireFields(t *testing.T) {
	t.Run("session lifecycle durations", func(t *testing.T) {
		var policy a13n.SessionLifecyclePolicy
		if err := json.Unmarshal([]byte(`{"idle_timeout_ms":2592000000,"max_lifetime_ms":18446744073709551615}`), &policy); err != nil {
			t.Fatal(err)
		}
		lifetime, ok := policy.MaxLifetimeMs.Get()
		if policy.IdleTimeoutMs != uint64(2592000000) || !ok || lifetime != uint64(1<<64-1) {
			t.Fatalf("invalid lifecycle policy: %+v", policy)
		}
	})
	t.Run("directory browse pagination", func(t *testing.T) {
		var directory a13n.Directory
		if err := json.Unmarshal([]byte(`{"binding":"binding","entries":[],"next_offset":9223372036854775807}`), &directory); err != nil {
			t.Fatal(err)
		}
		next, ok := directory.NextOffset.Get()
		if !ok || next != int64(1<<63-1) {
			t.Fatalf("next offset = %d, present = %t", next, ok)
		}
		body, err := json.Marshal(a13n.Browse{Offset: &next})
		if err != nil || !strings.Contains(string(body), `"offset":9223372036854775807`) {
			t.Fatalf("browse request = %s, %v", body, err)
		}
	})
	t.Run("uint32 capacities", func(t *testing.T) {
		var metrics a13n.SystemMetrics
		if err := json.Unmarshal([]byte(`{"logical_cpu_count":4294967295}`), &metrics); err != nil {
			t.Fatal(err)
		}
		var vm a13n.VMIsolation
		if err := json.Unmarshal([]byte(`{"mode":"vm","memory_mib":4294967295}`), &vm); err != nil {
			t.Fatal(err)
		}
		cpus, ok := metrics.LogicalCPUCount.Get()
		if !ok || cpus != uint32(1<<32-1) || vm.MemoryMib != uint32(1<<32-1) {
			t.Fatalf("logical CPU count = %d, present = %t; VM memory = %d", cpus, ok, vm.MemoryMib)
		}
	})
}

func TestEnvdMetricsDecodeUnsignedCountersAndAdditiveFields(t *testing.T) {
	const response = `{
		"sequence":9223372036854775808,
		"sampled_at":"2026-12-17T12:00:00Z",
		"sample_age_ms":0,"collection_duration_ms":1,
		"system":{"memory_total_bytes":2147483648,"future_metric":12},
		"connections":{"tcp_states":{"established":9223372036854775808},"tcp_total":null},
		"cgroup_v2":{
			"cpu_max":{"kind":"limited","period_usec":100000,"quota_usec":18446744073709551615,"future_detail":true},
			"memory_events":{},"pressure":{}
		},
		"future_sample_field":{"value":1}
	}`
	var sample a13n.MetricsSample
	if err := json.Unmarshal([]byte(response), &sample); err != nil {
		t.Fatal(err)
	}
	memory, hasMemory := sample.System.MemoryTotalBytes.Get()
	if !hasMemory || memory != 1<<31 || sample.Sequence != 1<<63 {
		t.Fatalf("lost system counter %d or sequence %d", memory, sample.Sequence)
	}
	connections, hasConnections := sample.Connections.Get()
	if !hasConnections || connections.TCPStates == nil || (*connections.TCPStates)["established"] != 1<<63 || !connections.TCPTotal.IsNull() {
		t.Fatalf("lost connection counter or nullability: %+v", connections)
	}
	cgroup, _ := sample.CgroupV2.Get()
	cpu, _ := cgroup.CPUMax.Get()
	limit, err := cpu.AsLimitedCPULimit()
	if err != nil || limit.QuotaUsec != 1<<64-1 || limit.PeriodUsec != 100000 {
		t.Fatalf("lost unsigned CPU limit: %+v, %v", limit, err)
	}
	for _, invalid := range []string{
		strings.Replace(response, `"sequence":9223372036854775808`, `"sequence":-1`, 1),
		strings.Replace(response, `"memory_total_bytes":2147483648`, `"memory_total_bytes":-1`, 1),
		strings.Replace(response, `"established":9223372036854775808`, `"established":18446744073709551616`, 1),
	} {
		var sample a13n.MetricsSample
		if err := json.Unmarshal([]byte(invalid), &sample); err == nil {
			t.Fatalf("decoded invalid unsigned metric: %s", invalid)
		}
	}
}

func TestPatchPresence(t *testing.T) {
	var credential a13n.EnteredCredential
	if err := credential.FromBearerCredential(a13n.BearerCredential{Token: ptr("example-only")}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		body     any
		wantJSON string
	}{
		{"omitted-agent", a13n.AgentUpdate{}, `{}`},
		{"omitted-model", a13n.ModelUpdate{}, `{}`},
		{"omitted-connection", a13n.ConnectionUpdate{}, `{}`},
		{"omitted-finding", a13n.FindingUpdate{}, `{}`},
		{"omitted-entry", a13n.EntryUpdate{}, `{}`},
		{"agent-null-and-empty", a13n.AgentUpdate{Description: a13n.Null[string](), Name: ptr("")}, `{"description":null,"name":""}`},
		{"agent-set", a13n.AgentUpdate{Description: a13n.Some("ready"), Labels: ptr(map[string]string{})}, `{"description":"ready","labels":{}}`},
		{"model-null-and-false", a13n.ModelUpdate{
			Description: a13n.Null[string](), CatalogRef: a13n.Null[a13n.CatalogRef](),
			Pricing: a13n.Null[a13n.ModelPricingEntry](), Enabled: ptr(false),
		}, `{"description":null,"catalog_ref":null,"pricing":null,"enabled":false}`},
		{"model-set", a13n.ModelUpdate{
			Description: a13n.Some("priced"), CatalogRef: a13n.Some(a13n.CatalogRef{Model: "sample", Provider: "vendor"}),
			Pricing: a13n.Some(a13n.ModelPricingEntry{ContextWindowTokens: a13n.Some(100), Model: "sample", Provider: "vendor", Rules: []a13n.ModelPriceRule{}}),
		}, `{"description":"priced","catalog_ref":{"model":"sample","provider":"vendor"},"pricing":{"context_window_tokens":100,"model":"sample","provider":"vendor","rules":[],"source":"","source_revision":""}}`},
		{"connection-null-and-false", a13n.ConnectionUpdate{Credential: a13n.Null[a13n.EnteredCredential](), Archived: ptr(false)}, `{"credential":null,"archived":false}`},
		{"connection-set", a13n.ConnectionUpdate{Credential: a13n.Some(credential)}, `{"credential":{"token":"example-only"}}`},
		{"finding-null", a13n.FindingUpdate{AssessmentNote: a13n.Null[string]()}, `{"assessment_note":null}`},
		{"finding-set", a13n.FindingUpdate{AssessmentNote: a13n.Some("")}, `{"assessment_note":""}`},
		{"entry-null", a13n.EntryUpdate{AgentRevisionID: a13n.Null[string]()}, `{"agent_revision_id":null}`},
		{"entry-set", a13n.EntryUpdate{AgentRevisionID: a13n.Some("arev_test")}, `{"agent_revision_id":"arev_test"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := json.Marshal(tc.body)
			got := decode[map[string]any](t, must(t, body, err))
			want := decode[map[string]any](t, []byte(tc.wantJSON))
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("PATCH marshaled as %s, want %s", body, tc.wantJSON)
			}
		})
	}
}

func TestValidationErrorDetailsAndInvalidSkillPolicy(t *testing.T) {
	client := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/agents/agt":
			w.Header().Set("X-Request-ID", "req-header")
			write(w, 400, `{"error":{"code":"invalid_argument","message":"Invalid request","request_id":"req-body","details":{"fields":[{"field":"name","reason":"string_too_short"},{"field":"labels","reason":"too_long"}],"kind":"agent","reason":"validation_failed"}}}`)
		case "/api/v1/agents/agt/revisions":
			write(w, 422, `{"error":{"code":"invalid_skill_policy","message":"Invalid skill policy","request_id":"req-policy","details":{"reason":"limit_exceeded","limit":8}}}`)
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			write(w, 404, `{}`)
		}
	})
	ctx := context.Background()
	agent := client.Agents.Handle("agt")
	_, err := agent.Update(ctx, `"agt:1"`, a13n.AgentUpdate{Name: ptr("")})
	var invalid *a13n.APIStatusError
	if !errors.Is(err, a13n.ErrBadRequest) || !errors.As(err, &invalid) || invalid.Code != "invalid_argument" || invalid.RequestID != "req-header" || invalid.Reason != "validation_failed" || string(invalid.Details["kind"]) != `"agent"` {
		t.Fatalf("lost validation error evidence: %v", err)
	}
	want := []a13n.FieldIssue{{Field: "name", Reason: "string_too_short"}, {Field: "labels", Reason: "too_long"}}
	if got := invalid.FieldIssues(); !reflect.DeepEqual(got, want) {
		t.Fatalf("field issues %+v, want %+v", got, want)
	}
	if !strings.Contains(err.Error(), "validation_failed") || strings.Contains(err.Error(), "string_too_short") {
		t.Fatalf("unexpected validation diagnostic: %v", err)
	}

	_, err = agent.Revisions.Create(ctx, `"agt:1"`, a13n.AgentRevisionCreate{})
	var policy *a13n.APIStatusError
	if !errors.Is(err, a13n.ErrUnprocessableEntity) || !errors.As(err, &policy) || a13n.ErrorCode(policy.Code) != a13n.ErrorCodeInvalidSkillPolicy || policy.Reason != "limit_exceeded" || policy.RequestID != "req-policy" || string(policy.Details["limit"]) != "8" || policy.FieldIssues() != nil {
		t.Fatalf("lost policy error evidence: %v", err)
	}
	if got := (&a13n.APIStatusError{Details: map[string]json.RawMessage{"fields": json.RawMessage(`{"name":"invalid"}`)}}).FieldIssues(); got != nil {
		t.Fatalf("malformed field issues interpreted as %+v", got)
	}
}

func TestCloudflareDeploymentPageRetainsAvailabilityAndPaginates(t *testing.T) {
	var hits atomic.Int32
	client := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path != "/api/v1/cloudflare-deployments" || r.URL.Query().Get("limit") != "1" {
			t.Errorf("wrong list request: %s", r.URL)
		}
		switch r.URL.Query().Get("cursor") {
		case "unavailable":
			write(w, 200, `{"available":false,"items":[],"next_cursor":null}`)
		case "start":
			write(w, 200, `{"available":true,"items":[],"next_cursor":"more"}`)
		case "more":
			write(w, 200, `{"available":true,"items":[{"id":"deployment"}],"next_cursor":"unread"}`)
		default:
			t.Errorf("unexpected cursor: %s", r.URL.RawQuery)
			write(w, 400, `{}`)
		}
	})
	ctx := context.Background()
	resource := client.Providers.CloudflareDeployments
	limit := 1
	page, err := resource.List(ctx, &a13n.ListCloudflareDeploymentsParams{Limit: &limit, Cursor: ptr("unavailable")})
	page = must(t, page, err)
	if page.Available == nil || *page.Available || page.NextCursor != nil || len(page.Items) != 0 {
		t.Fatalf("lost deployment availability: %+v", page)
	}
	params := &a13n.ListCloudflareDeploymentsParams{Limit: &limit, Cursor: ptr("start")}
	for item, err := range resource.All(ctx, params) {
		if err != nil || item.ID != "deployment" {
			t.Fatalf("unexpected deployment: %+v (%v)", item, err)
		}
		break
	}
	if hits.Load() != 3 || *params.Cursor != "start" {
		t.Fatalf("pagination requested %d pages or changed caller cursor: %+v", hits.Load(), params)
	}
}

func TestDesktopCommandsUseControlETag(t *testing.T) {
	var writes atomic.Int32
	client := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/environments/env/desktop-control":
			w.Header().Set("ETag", `"control:3"`)
			write(w, 200, `{"id":"control","version":3}`)
		case "POST /api/v1/environments/env/desktop-control/takeover":
			writes.Add(1)
			if r.Header.Get("If-Match") != `"control:3"` {
				t.Errorf("wrong takeover ETag: %q", r.Header.Get("If-Match"))
			}
			write(w, 200, `{"id":"control","version":4}`)
		case "POST /api/v1/environments/env/desktop-control/handback":
			writes.Add(1)
			if r.Header.Get("If-Match") != `"control:4"` {
				t.Errorf("wrong handback ETag: %q", r.Header.Get("If-Match"))
			}
			write(w, 200, `{"id":"control","version":5}`)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			write(w, 404, `{}`)
		}
	})
	ctx := context.Background()
	control := client.Environments.Handle("env").DesktopControl
	body := a13n.DesktopTakeover{ThreadID: "thr"}
	if _, err := control.Takeover(ctx, "", body); !errors.Is(err, a13n.ErrPreconditionRequired) {
		t.Fatalf("missing precondition: %v", err)
	}
	var raw a13n.RawResponse
	state, err := control.Get(ctx, a13n.WithResponseInto(&raw))
	state = must(t, state, err)
	if state.ETag() != raw.Headers.Get("ETag") {
		t.Fatalf("wrong Control ETag: %s", state.ETag())
	}
	state, err = control.Takeover(ctx, state.ETag(), body)
	state = must(t, state, err)
	state, err = control.Handback(ctx, state.ETag())
	if must(t, state, err).Version != 5 || writes.Load() != 2 {
		t.Fatal("expected exactly one takeover and one handback")
	}
}

func TestFrozenReadRetryOptOut(t *testing.T) {
	var hits atomic.Int32
	client := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Retry-After", "0")
		write(w, 503, `{"error":{"code":"unavailable"}}`)
	})
	ctx := context.Background()
	_, callbackErr := client.Connections.Callback.Get(ctx, &a13n.CompleteAuthorizationParams{State: "single-use-state"})
	_, sessionErr := client.Sessions.Handle("ses").Stream(ctx)
	_, threadErr := client.Threads.Handle("thr").Stream(ctx, nil)
	if !errors.Is(callbackErr, a13n.ErrServer) || !errors.Is(sessionErr, a13n.ErrServer) || !errors.Is(threadErr, a13n.ErrServer) || hits.Load() != 3 {
		t.Fatalf("expected one request per operation, got %d: %v / %v / %v", hits.Load(), callbackErr, sessionErr, threadErr)
	}
}
