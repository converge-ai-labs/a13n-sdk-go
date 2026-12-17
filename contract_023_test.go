package a13n

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	"github.com/converge-ai-labs/a13n-sdk-go/internal/wire/sessionstream"
)

func TestBudgetLimitAndPatchJSON(t *testing.T) {
	for _, test := range []struct {
		limit BudgetLimitAmount
		wire  string
	}{
		{BudgetLimitNumber(10), `10`},
		{BudgetLimitNumber(25.5), `25.5`},
		{BudgetLimitString("10.50"), `"10.50"`},
	} {
		t.Run(test.wire, func(t *testing.T) {
			want := `{"limit_amount":` + test.wire + `}`
			patch := BudgetUpdate{LimitAmount: test.limit}
			assertContractJSON(t, marshalContract(t, patch), []byte(want))
			var decoded BudgetCreate
			create := BudgetCreate{LimitAmount: test.limit, Scope: BudgetScopeWorkspace, Period: BudgetPeriodDay, Metric: BudgetMetricUsd, Mode: BudgetModeNotify}
			assertContractJSON(t, marshalContract(t, create), []byte(`{"scope":"workspace","period":"day","metric":"usd","mode":"notify","limit_amount":`+test.wire+`}`))
			if err := json.Unmarshal([]byte(want), &decoded); err != nil {
				t.Fatal(err)
			}
			assertContractJSON(t, marshalContract(t, BudgetUpdate{LimitAmount: decoded.LimitAmount}), []byte(want))
		})
	}
	var exact BudgetLimitAmount
	if err := json.Unmarshal([]byte(`12345678901234.123456`), &exact); err != nil {
		t.Fatal(err)
	}
	if value, ok := exact.AsNumber(); !ok || value != "12345678901234.123456" {
		t.Fatalf("decimal number lost precision: %q", value)
	}
	if value, ok := BudgetLimitString("10.50").AsString(); !ok || value != "10.50" {
		t.Fatalf("decimal string lost spelling: %q", value)
	}
	if _, err := json.Marshal(BudgetCreate{}); err == nil {
		t.Fatal("zero required limit encoded without an error")
	}
	for _, invalid := range []string{`null`, `false`, `{}`, `[]`} {
		if err := json.Unmarshal([]byte(`{"limit_amount":`+invalid+`}`), new(BudgetUpdate)); err == nil {
			t.Errorf("BudgetUpdate accepted %s as a limit amount", invalid)
		}
	}
	assertContractJSON(t, marshalContract(t, BudgetUpdate{}), []byte(`{}`))
	assertContractJSON(t, marshalContract(t, BudgetUpdate{ResetDay: Null[int](), WarningPercent: Null[int]()}), []byte(`{"reset_day":null,"warning_percent":null}`))
	off, midnight, timezone := false, 0, "UTC"
	mode, period := BudgetModeBlock, BudgetPeriodMonth
	assertContractJSON(t, marshalContract(t, BudgetUpdate{
		Enabled: &off, ResetHour: &midnight, Timezone: &timezone, Mode: &mode, Period: &period,
		ResetDay: Some(2), WarningPercent: Some(90),
	}), []byte(`{"enabled":false,"reset_hour":0,"timezone":"UTC","mode":"block","period":"month","reset_day":2,"warning_percent":90}`))
}

func TestBudgetReadbackPreservesNumericPrecision(t *testing.T) {
	var budget Budget
	if err := json.Unmarshal([]byte(`{"limit_amount":"25.50","spent_amount":"0.000123","progress_percent":0.123456789}`), &budget); err != nil {
		t.Fatal(err)
	}
	if budget.LimitAmount != "25.50" || budget.SpentAmount != "0.000123" || float64(budget.ProgressPercent) != 0.123456789 {
		t.Fatalf("lost Budget readback precision: %+v", budget)
	}
}

func TestToolPrefixWirePresence(t *testing.T) {
	for _, raw := range []string{`"github"`, `true`, `false`} {
		t.Run(raw, func(t *testing.T) {
			var prefix ToolPrefix
			if err := json.Unmarshal([]byte(raw), &prefix); err != nil {
				t.Fatal(err)
			}
			if got := string(marshalContract(t, prefix)); got != raw {
				t.Fatalf("got %s want %s", got, raw)
			}
			assertContractJSON(t, marshalContract(t, MCPConfig{URL: "https://example.com", ToolPrefix: &prefix}), []byte(`{"url":"https://example.com","tool_prefix":`+raw+`}`))
			assertContractJSON(t, marshalContract(t, ConnectorConfig{App: "github", Actions: []string{}, ToolPrefix: &prefix}), []byte(`{"app":"github","actions":[],"tool_prefix":`+raw+`}`))
		})
	}
	for _, test := range []struct {
		wire      string
		set, null bool
	}{
		{`{"connection_id":"conn"}`, false, false},
		{`{"connection_id":"conn","tool_prefix":null,"tool_prefix_explicit":null}`, true, true},
		{`{"connection_id":"conn","tool_prefix":false,"tool_prefix_explicit":false}`, true, false},
		{`{"connection_id":"conn","tool_prefix":true,"tool_prefix_explicit":true}`, true, false},
		{`{"connection_id":"conn","tool_prefix":"github","tool_prefix_explicit":true}`, true, false},
	} {
		t.Run(test.wire, func(t *testing.T) {
			var rest ConnectionSelection
			var stream sessionstream.ConnectionSelection
			for _, target := range []any{&rest, &stream} {
				if err := json.Unmarshal([]byte(test.wire), target); err != nil {
					t.Fatal(err)
				}
				assertContractJSON(t, marshalContract(t, target), []byte(test.wire))
			}
			if rest.ToolPrefix.IsSet() != test.set || rest.ToolPrefix.IsNull() != test.null || rest.ToolPrefixExplicit.IsSet() != test.set || rest.ToolPrefixExplicit.IsNull() != test.null {
				t.Fatal("lost REST prefix presence")
			}
			if !reflect.DeepEqual(rest.ToolPrefix, stream.ToolPrefix) || !reflect.DeepEqual(rest.ToolPrefixExplicit, stream.ToolPrefixExplicit) {
				t.Fatal("session and REST prefix presence differ")
			}
		})
	}
	for _, raw := range []string{`"github"`, `false`, `null`} {
		var source DiscoverySource
		wire := []byte(`{"id":"conn","kind":"connections","display_name":"Github","description":"GitHub tools","group_name":"github","fallback_group_name":"conn-any","default_tool_prefix":` + raw + `}`)
		if err := json.Unmarshal(wire, &source); err != nil {
			t.Fatal(err)
		}
		if source.FallbackGroupName == nil || *source.FallbackGroupName != "conn-any" {
			t.Fatal("missing discovery fallback group")
		}
		assertContractJSON(t, marshalContract(t, source), wire)
	}
	var source DiscoverySource
	if err := json.Unmarshal([]byte(`{"fallback_group_name":null}`), &source); err != nil || source.FallbackGroupName != nil || source.DefaultToolPrefix.IsSet() {
		t.Fatalf("invalid empty DiscoverySource fields: %+v, %v", source, err)
	}
	assertContractJSON(t, marshalContract(t, MCPConfig{URL: "https://example.com"}), []byte(`{"url":"https://example.com"}`))
}

func TestPlatformGroupsAndAudioInputWire(t *testing.T) {
	want := []PlatformGroup{PlatformGroupAgents, PlatformGroupConnections, PlatformGroupEgressCredentials, PlatformGroupEnvironmentTemplates, PlatformGroupEnvironments, PlatformGroupExecution, PlatformGroupExecutionControl, PlatformGroupModels, PlatformGroupProviders, PlatformGroupSchedules, PlatformGroupSkills, PlatformGroupSubscriptions, PlatformGroupUsage}
	const list = `["agents","connections","egress_credentials","environment_templates","environments","execution","execution_control","models","providers","schedules","skills","subscriptions","usage"]`
	var schema struct {
		Components struct{ Schemas map[string]unionSchema }
	}
	readContractJSON(t, "openapi.json", &schema)
	if n := len(schema.Components.Schemas["PlatformGroup"].Enum); n != len(want) {
		t.Fatalf("OpenAPI defines %d PlatformGroup values, testing %d", n, len(want))
	}
	var streamSchema struct {
		Defs map[string]unionSchema `json:"$defs"`
	}
	readContractJSON(t, "session-stream.schema.json", &streamSchema)
	for _, values := range [][]any{streamSchema.Defs["PlatformGroup"].Enum, schema.Components.Schemas["PlatformGroup"].Enum} {
		var names []string
		for _, value := range values {
			name, ok := value.(string)
			if !ok {
				t.Fatalf("PlatformGroup enum contains %T", value)
			}
			names = append(names, name)
		}
		slices.Sort(names)
		assertContractJSON(t, marshalContract(t, names), []byte(list))
	}

	groupJSON := []byte(`{"description":"platform","connections":[],"platform_groups":` + list + `}`)
	var group ToolSearchGroup
	var stream sessionstream.ToolSearchGroup
	for _, target := range []any{&group, &stream} {
		if err := json.Unmarshal(groupJSON, target); err != nil {
			t.Fatal(err)
		}
		assertContractJSON(t, marshalContract(t, target), groupJSON)
	}
	if !slices.Equal(group.PlatformGroups, want) {
		t.Fatal("missing REST PlatformGroups")
	}
	if len(stream.PlatformGroups) != len(want) {
		t.Fatal("missing Session Stream PlatformGroups")
	}
	const wire = `{"audio_input":{"max_audio_bytes":1024}}`
	var model HarnessModelCharacteristics
	if err := json.Unmarshal([]byte(wire), &model); err != nil {
		t.Fatal(err)
	}
	if policy := model.AudioInput; policy == nil || policy.MaxAudioBytes == nil || *policy.MaxAudioBytes != 1024 {
		t.Fatal("audio input policy did not decode")
	}
	assertContractJSON(t, marshalContract(t, model), []byte(wire))
}

func TestBudgetPaginationAndPreflightWire(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/api/v1/budgets" || r.Method != http.MethodGet {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
		}
		q := r.URL.Query()
		if q.Get("scope") != "agent" || q.Get("agent_id") != "agt_fixture" || q.Get("principal_id") != "ppl_fixture" || q.Get("limit") != "1" {
			t.Errorf("filters dropped: %v", q)
		}
		switch q.Get("cursor") {
		case "":
			_, _ = io.WriteString(w, `{"items":[],"next_cursor":"cursor+next"}`)
		case "cursor+next":
			_, _ = io.WriteString(w, `{"items":[{"id":"bgt_fixture"}],"next_cursor":null}`)
		default:
			t.Errorf("bad cursor: %v", q)
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	client, err := NewClient(WithServiceURL(server.URL), WithAPIKey("key"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	budget := client.Budgets.Handle("bgt_fixture")
	_, updateErr := budget.Update(ctx, "", BudgetUpdate{})
	_, resetErr := budget.Reset(ctx, "")
	for _, err := range []error{updateErr, resetErr, budget.Delete(ctx, "")} {
		if !errors.Is(err, ErrPreconditionRequired) {
			t.Fatalf("missing If-Match was not rejected: %v", err)
		}
	}
	limit, agent, principal, scope := 1, "agt_fixture", "ppl_fixture", ListBudgetsParamsScopeAgent
	var ids []string
	for item, err := range client.Budgets.All(ctx, &ListBudgetsParams{Limit: &limit, AgentID: &agent, PrincipalID: &principal, Scope: &scope}) {
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, item.ID)
	}
	if requests != 2 || !slices.Equal(ids, []string{"bgt_fixture"}) {
		t.Fatalf("%d requests, got IDs %v", requests, ids)
	}
}

func TestBudgetConflictAndLifecycleKinds(t *testing.T) {
	for _, kind := range []LifecycleKind{LifecycleKindBudgetWarning, LifecycleKindBudgetExceeded} {
		want := map[LifecycleKind]string{LifecycleKindBudgetWarning: "budget.warning", LifecycleKindBudgetExceeded: "budget.exceeded"}[kind]
		assertContractJSON(t, marshalContract(t, kind), []byte(fmt.Sprintf(`%q`, want)))
	}
	const details = `{"kind":"budget","reason":"budget_exceeded","resets_at":"2026-12-18T00:00:00Z"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, `{"error":{"code":"conflict","details":`+details+`}}`)
	}))
	defer server.Close()
	client, err := NewClient(WithServiceURL(server.URL), WithAPIKey("key"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Agents.Handle("agt").Run(context.Background(), Text("hello"))
	var status *APIStatusError
	if !errors.Is(err, ErrConflict) || !errors.As(err, &status) || status.StatusCode != http.StatusConflict {
		t.Fatalf("lost budget conflict status: %v", err)
	}
	assertContractJSON(t, marshalContract(t, status.Details), []byte(details))
}

func TestDiscoverySourceRejectsUnresolvedTruePrefix(t *testing.T) {
	var source DiscoverySource
	if err := json.Unmarshal([]byte(`{"default_tool_prefix":true}`), &source); err == nil {
		t.Fatal("DiscoverySource accepted true for a resolved prefix")
	}
	source.DefaultToolPrefix = Some(DefaultToolPrefix(ToolPrefixEnabled(true)))
	if body, err := json.Marshal(source); err == nil {
		t.Fatalf("DiscoverySource sent true for a resolved prefix: %s", body)
	}
}

func TestOverlayWritersStampSingleTagsAndValidateSharedKind(t *testing.T) {
	for _, test := range []struct {
		kind string
		set  func(*OverlayItem) error
	}{
		{"point", func(item *OverlayItem) error { return item.FromOverlayPoint(OverlayPoint{}) }},
		{"point", func(item *OverlayItem) error { return item.MergeOverlayPoint(OverlayPoint{Kind: "ellipse"}) }},
		{"label", func(item *OverlayItem) error { return item.FromOverlayLabel(OverlayLabel{Kind: "arrow"}) }},
		{"label", func(item *OverlayItem) error { return item.MergeOverlayLabel(OverlayLabel{}) }},
		{"arrow", func(item *OverlayItem) error { return item.FromOverlayArrow(OverlayArrow{}) }},
		{"arrow", func(item *OverlayItem) error { return item.MergeOverlayArrow(OverlayArrow{Kind: "point"}) }},
	} {
		var item OverlayItem
		if err := test.set(&item); err != nil {
			t.Fatal(err)
		}
		if got, err := item.Discriminator(); err != nil || got != test.kind {
			t.Fatalf("got discriminator %q (%v), want %q", got, err, test.kind)
		}
	}
	const existing = `{"kind":"box","id":"retained"}`
	for _, kind := range []OverlayShapeKind{"", "point"} {
		var item OverlayItem
		if err := json.Unmarshal([]byte(existing), &item); err != nil {
			t.Fatal(err)
		}
		shape := OverlayShape{Kind: kind}
		for _, set := range []func(OverlayShape) error{item.FromOverlayShape, item.MergeOverlayShape} {
			if err := set(shape); err == nil {
				t.Fatalf("accepted invalid shape discriminator %q", kind)
			}
			if shape.Kind != kind {
				t.Fatal("changed caller's input kind")
			}
			assertContractJSON(t, marshalContract(t, item), []byte(existing))
		}
	}
	for _, kind := range []OverlayShapeKind{OverlayShapeKindBox, OverlayShapeKindEllipse} {
		var item OverlayItem
		if err := item.MergeOverlayShape(OverlayShape{Kind: kind}); err != nil {
			t.Fatal(err)
		}
		if got, err := item.Discriminator(); err != nil || got != string(kind) {
			t.Fatalf("got shape discriminator %q (%v), want %q", got, err, kind)
		}
	}
	var future OverlayItem
	const raw = `{"kind":"future-overlay","new_field":true}`
	if err := json.Unmarshal([]byte(raw), &future); err != nil {
		t.Fatal(err)
	}
	assertContractJSON(t, marshalContract(t, future), []byte(raw))
}
