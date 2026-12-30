package a13n

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/converge-ai-labs/a13n-sdk-go/internal/wire"
	"github.com/converge-ai-labs/a13n-sdk-go/internal/wire/sessionstream"
)

type unionSchema struct {
	Ref           string `json:"$ref"`
	Type          string
	Format        string
	Pattern       string
	Const         json.RawMessage
	Enum          []any
	Default       json.RawMessage
	Required      []string
	Properties    map[string]unionSchema
	Items         *unionSchema
	OneOf, AnyOf  []unionSchema
	Discriminator struct {
		Mapping      map[string]string
		PropertyName string
	}
}

type unionCase struct {
	schema unionSchema
	defs   map[string]unionSchema
}

func inventoryUnions(t *testing.T) map[string]unionCase {
	t.Helper()
	out := make(map[string]unionCase)
	for _, file := range []string{"openapi.json", "session-stream.schema.json", "thread-stream.schema.json", "realtime-stream.schema.json"} {
		var doc struct {
			Components struct{ Schemas map[string]unionSchema }
			Defs       map[string]unionSchema `json:"$defs"`
		}
		var raw any
		readContractJSON(t, file, &doc)
		readContractJSON(t, file, &raw)
		defs := doc.Defs
		if file == "openapi.json" {
			defs = doc.Components.Schemas
		}
		var walk func(string, any)
		walk = func(path string, value any) {
			switch v := value.(type) {
			case map[string]any:
				if v["anyOf"] != nil || v["oneOf"] != nil {
					b, _ := json.Marshal(v)
					var s unionSchema
					if err := json.Unmarshal(b, &s); err != nil {
						t.Fatalf("%s: %v", path, err)
					}
					if len(s.branches()) > 1 {
						out[path] = unionCase{s, defs}
					}
				}
				for name, child := range v {
					walk(path+"/"+name, child)
				}
			case []any:
				for i, child := range v {
					walk(fmt.Sprintf("%s/%d", path, i), child)
				}
			}
		}
		walk(strings.TrimSuffix(strings.TrimSuffix(file, ".json"), "-stream.schema"), raw)
	}
	return out
}

func (s unionSchema) branches() []unionSchema {
	if len(s.OneOf) != 0 {
		return s.OneOf
	}
	return slices.DeleteFunc(slices.Clone(s.AnyOf), func(s unionSchema) bool { return s.Type == "null" })
}

func (s unionCase) resolve(ref string) unionSchema {
	name := ref[strings.LastIndexByte(ref, '/')+1:]
	return s.defs[name]
}

// Produce deterministic wire examples from the raw branch, independently of the
// generated tags and JSON methods, including non-zero witnesses for fields.
func (s unionCase) sample(t *testing.T, schema unionSchema, depth int) any {
	t.Helper()
	if depth > 20 {
		t.Fatal("recursive required union example")
	}
	if schema.Ref != "" {
		return s.sample(t, s.resolve(schema.Ref), depth+1)
	}
	if schema.Const != nil {
		return schema.Const
	}
	if len(schema.Enum) > 0 {
		return schema.Enum[0]
	}
	if choices := schema.branches(); len(choices) != 0 {
		return s.sample(t, choices[0], depth+1)
	}
	switch schema.Type {
	case "object":
		fields := make(map[string]any)
		for _, key := range schema.Required {
			fields[key] = s.sample(t, schema.Properties[key], depth+1)
		}
		for _, key := range slices.Sorted(maps.Keys(schema.Properties)) {
			prop := schema.Properties[key]
			if prop.Const != nil || (len(fields) == 0 && prop.Type != "") {
				fields[key] = s.sample(t, prop, depth+1)
			}
		}
		return fields
	case "string":
		switch schema.Format {
		case "date-time":
			return "2026-01-02T03:04:05Z"
		case "date":
			return "2026-01-02"
		case "uuid":
			return "bb4512bb-16d1-4a44-8016-c18f68ca0f07"
		case "uri", "uri-reference":
			return "https://example.invalid/fixture"
		case "byte":
			return "Zml4dHVyZQ=="
		}
		if strings.HasPrefix(schema.Pattern, "^(?!^[-+.") {
			return "12345.670890123456789"
		}
		if strings.Contains(schema.Pattern, "[0-9a-f]{20,32}") {
			return "obj_0123456789abcdef0123"
		}
		return "fixture"
	case "integer":
		return 17
	case "number":
		return 1.25
	case "boolean":
		return true
	case "array":
		if depth > 10 || schema.Items == nil {
			return []any{}
		}
		return []any{s.sample(t, *schema.Items, depth+1)}
	default:
		return nil
	}
}

func TestRawContractUnions(t *testing.T) {
	cases := inventoryUnions(t)
	// Register Go types, not the tags, branch list or expected wire values. Both
	// directional schemas and both ItemChange protocols exercise the shared Go type.
	http := map[string]any{
		"AgentConfig-Input/properties/lazy_environment":      AgentConfig_LazyEnvironment{},
		"AgentConfig-Output/properties/lazy_environment":     AgentConfig_LazyEnvironment{},
		"AgentConfig-Input/properties/skill_sync":            SkillSync{},
		"AgentConfig-Output/properties/skill_sync":           SkillSync{},
		"AgentConfig-Input/properties/tool_search":           AgentConfig_ToolSearch{},
		"AgentConfig-Output/properties/tool_search":          AgentConfig_ToolSearch{},
		"AgentOverride-Input/properties/lazy_environment":    AgentOverride_LazyEnvironment{},
		"AgentOverride-Output/properties/lazy_environment":   AgentOverride_LazyEnvironment{},
		"AgentOverride-Input/properties/skill_sync/anyOf/0":  SkillSync{},
		"AgentOverride-Output/properties/skill_sync/anyOf/0": SkillSync{},
		"AgentOverride-Input/properties/tool_search":         AgentOverride_ToolSearch{},
		"AgentOverride-Output/properties/tool_search":        AgentOverride_ToolSearch{},
		"ApprovalDecision":                                    ApprovalDecision{},
		"AuthenticationCase/properties/equals":                AuthenticationCase_Equals{},
		"BudgetCreate/properties/limit_amount":                BudgetLimitAmount{},
		"BudgetUpdate/properties/limit_amount":                BudgetLimitAmount{},
		"ConnectionSelection/properties/tool_prefix":          ToolPrefix{},
		"ConnectorConfig/properties/tool_prefix":              ToolPrefix{},
		"DiscoverySource/properties/default_tool_prefix":      DefaultToolPrefix{},
		"CredentialCreate":                                    CredentialCreate{},
		"CredentialRotation":                                  CredentialRotation{},
		"ExternalSecretRef/properties/version":                ExternalSecretRef_Version{},
		"McpConfig/properties/tool_prefix":                    ToolPrefix{},
		"BrowserBindingInput-Input":                           BrowserBindingInput{},
		"CallResult":                                          CallResult{},
		"CollectorStatus/properties/state":                    CollectorStatus_State{},
		"ConnectionConfig":                                    ConnectionConfig{},
		"CpuLimit":                                            CPULimit{},
		"DynamicSubagents-Input/properties/default_thinking":  DynamicSubagents_DefaultThinking{},
		"DynamicSubagents-Output/properties/default_thinking": DynamicSubagents_DefaultThinking{},
		"EgressDestinations":                                  EgressDestinations{},
		"EnteredCredential":                                   EnteredCredential{},
		"EnvironmentQuery/properties/metric":                  EnvironmentQuery_Metric{},
		"GeometryChange/properties/size":                      GeometryChange_Size{},
		"IceServer/properties/urls":                           IceServer_Urls{},
		"ItemPage/properties/items/items":                     ItemPage_Items_Item{},
		"MemoryLimit":                                         MemoryLimit{},
		"ModelCatalogPage/properties/items/items":             ModelCatalogPage_Items_Item{},
		"OrganizationPolicy/properties/trigger":               OrganizationPolicy_Trigger{},
		"OrganizationTarget":                                  OrganizationTarget{},
		"OutputAlternative":                                   OutputAlternative{},
		"OutputDefinition":                                    OutputDefinition{},
		"PanelQuery":                                          PanelQuery{},
		"Part":                                                Part{},
		"RecipeOverrides/properties/volumes":                  RecipeOverrides_Volumes{},
		"RunEnvironment-Input":                                RunEnvironment{},
		"RunEnvironment-Output":                               RunEnvironment{},
		"RunView/properties/memory_mounts/items":              RunView_MemoryMounts_Item{},
		"RunView/properties/pending":                          RunView_Pending{},
		"SandboxPolicy":                                       SandboxPolicy{},
		"SavedTarget":                                         SavedTarget{},
		"ScheduleRule":                                        ScheduleRule{},
		"SessionIsolation":                                    SessionIsolation{},
		"SkillCreate/properties/source":                       SkillCreate_Source{},
		"SkillManifest/properties/source":                     SkillManifest_Source{},
		"SkillRevisionCreate/properties/source":               SkillRevisionCreate_Source{},
		"SkillRevisionSummary/properties/source":              SkillRevisionSummary_Source{},
		"SkillTrigger":                                        SkillTrigger{},
		"SkillValidate/properties/source":                     SkillValidate_Source{},
		"SpanReadPage/properties/items/items":                 SpanReadPage_Items_Item{},
		"Target":                                              Target{},
		"ThemeView/properties/description":                    ThemeView_Description{},
		"ThemeView/properties/label":                          ThemeView_Label{},
		"ToolPermissionSetting":                               ToolPermissionSetting{},
		"ToolsetKey":                                          ToolsetKey{},
		"TypedQuery/properties/metric":                        TypedQuery_Metric{},
	}
	session := map[string]any{
		"AgentOverride/properties/lazy_environment":    sessionstream.AgentOverride_LazyEnvironment{},
		"AgentOverride/properties/skill_sync/anyOf/0":  sessionstream.SkillSync{},
		"AgentOverride/properties/tool_search":         sessionstream.AgentOverride_ToolSearch{},
		"ApprovalDecision":                             sessionstream.ApprovalDecision{},
		"CallResult":                                   sessionstream.CallResult{},
		"DynamicSubagents/properties/default_thinking": sessionstream.DynamicSubagents_DefaultThinking{},
		"EgressDestinations":                           sessionstream.EgressDestinations{},
		"ConnectionSelection/properties/tool_prefix":   ToolPrefix{},
		"ItemChange":                                   ItemChange{},
		"OutputAlternative":                            sessionstream.OutputAlternative{},
		"OutputDefinition":                             sessionstream.OutputDefinition{},
		"Part":                                         sessionstream.Part{},
		"RunEnvironment":                               sessionstream.RunEnvironment{},
		"RunView/properties/memory_mounts/items":       sessionstream.RunView_MemoryMounts_Item{},
		"RunView/properties/pending":                   sessionstream.RunView_Pending{},
		"SandboxPolicy":                                sessionstream.SandboxPolicy{},
		"ScheduleRule":                                 sessionstream.ScheduleRule{},
		"SessionIsolation":                             sessionstream.SessionIsolation{},
		"SkillTrigger":                                 sessionstream.SkillTrigger{},
		"ToolPermissionSetting":                        sessionstream.ToolPermissionSetting{},
		"ToolsetKey":                                   sessionstream.ToolsetKey{},
	}
	input := map[string]any{
		"/api/v1/environments/post":                                               CreateEnvironmentBody{},
		"/api/v1/environments/{environment_id}/files/post":                        AccessInstanceFilesBody{},
		"/api/v1/metrics-data-sources/{source_id}/query/post":                     QueryMetricsDataSourceBody{},
		"/api/v1/threads/{thread_id}/environments/{mount_name}/files/post":        AccessMountedFilesBody{},
		"/api/v1/threads/{thread_id}/tool-executions/{execution_id}/respond/post": ToolExecutionResponse{},
	}
	response := map[string]any{
		"/api/v1/agents/{agent_id}/revisions/get":                                      wire.ListAgentRevisions200JSONResponseBody{},
		"/api/v1/agents/{agent_id}/revisions/{revision_id}/get":                        GetAgentRevisionResult{},
		"/api/v1/connections/{connection_id}/tools/definitions/get":                    DefineConnectionToolsResult{},
		"/api/v1/connector-providers/{provider_id}/apps/{app}/actions/definitions/get": DefineConnectorActionsResult{},
		"/api/v1/devices/{device_id}/metrics/query/post":                               QueryDeviceMetricsResult{},
		"/api/v1/environments/{environment_id}/files/post":                             AccessInstanceFilesResult{},
		"/api/v1/environments/{environment_id}/metrics/query/post":                     QueryEnvironmentMetricsResult{},
		"/api/v1/model-catalog/get":                                                    wire.GetModelCatalog200JSONResponseBody{},
		"/api/v1/runs/{run_id}/get":                                                    wire.GetRun200JSONResponseBody{},
		"/api/v1/runs/{run_id}/agent/get":                                              GetRunAgentResult{},
		"/api/v1/runs/{run_id}/attempts/{attempt_id}/trace/get":                        wire.ListAttemptSpans200JSONResponseBody{},
		"/api/v1/runs/{run_id}/contents/{content_id}/get":                              GetRunContentResult{},
		"/api/v1/runs/{run_id}/items/get":                                              wire.ListRunItems200JSONResponseBody{},
		"/api/v1/sessions/get":                                                         wire.ListSessions200JSONResponseBody{},
		"/api/v1/threads/get":                                                          wire.ListThreads200JSONResponseBody{},
		"/api/v1/threads/{thread_id}/environments/{mount_name}/files/post":             AccessMountedFilesResult{},
		"/api/v1/threads/{thread_id}/inbox/get":                                        wire.ListInbox200JSONResponseBody{},
		"/api/v1/threads/{thread_id}/inbox/{entry_id}/get":                             wire.GetInboxEntry200JSONResponseBody{},
		"/api/v1/toolsets/definitions/get":                                             DefineToolsetsResult{},
		"/api/v1/traces/get":                                                           wire.ListTraces200JSONResponseBody{},
		"/api/v1/traces/{trace_id}/get":                                                GetTraceResult{},
		"/api/v1/traces/{trace_id}/spans/get":                                          wire.ListTraceSpans200JSONResponseBody{},
	}
	check := func(path string, typ any) {
		t.Helper()
		s, ok := cases[path]
		if !ok {
			t.Errorf("registered Go union not found in the contract: %s", path)
			return
		}
		delete(cases, path)
		t.Run(path, func(t *testing.T) {
			s.checkBinding(t, reflect.TypeOf(typ))
			if _, ok := typ.(wire.ListRunItems200JSONResponseBody); ok {
				s.checkRunItemWindow(t)
			}
		})
	}
	for path, typ := range http {
		check("openapi/components/schemas/"+path, typ)
	}
	for path, typ := range session {
		check("session/$defs/"+path, typ)
	}
	check("thread/$defs/ItemChange", ItemChange{})
	check("realtime/$defs/DesktopOverlaySnapshot/properties/items/items", OverlayItem{})
	for path, typ := range input {
		check("openapi/paths/"+path+"/requestBody/content/application/json/schema", typ)
	}
	for path, typ := range response {
		check("openapi/paths/"+path+"/responses/200/content/application/json/schema", typ)
	}
	checkProjectedUnions(t, cases)
	if len(cases) != 0 {
		t.Errorf("uncovered contract unions: %v", slices.Sorted(maps.Keys(cases)))
	}
}

func (s unionCase) checkBinding(t *testing.T, typ reflect.Type) {
	t.Helper()
	if typ == reflect.TypeFor[CredentialCreate]() || typ == reflect.TypeFor[CredentialRotation]() {
		// These branches constrain fields on a shared object rather than wrapping different JSON types.
		var _ *CredentialValue = CredentialCreate{}.Value
		var _ *CredentialValue = CredentialRotation{}.Value
		var _ *ExternalSecretRef = CredentialCreate{}.SecretRef
		var _ *ExternalSecretRef = CredentialRotation{}.SecretRef
		for _, branch := range s.schema.OneOf {
			shape := s.schema
			shape.OneOf = nil
			shape.Required = append(slices.Clone(shape.Required), branch.Required...)
			expected := marshalContract(t, s.sample(t, shape, 0))
			value := reflect.New(typ).Interface()
			if err := json.Unmarshal(expected, value); err != nil {
				t.Fatal(err)
			}
			assertContractJSON(t, marshalContract(t, value), expected)
		}
		return
	}
	if typ == reflect.TypeFor[BudgetLimitAmount]() || typ == reflect.TypeFor[ToolPrefix]() || typ == reflect.TypeFor[DefaultToolPrefix]() {
		for _, branch := range s.schema.branches() {
			expected := marshalContract(t, s.sample(t, branch, 0))
			value := reflect.New(typ).Interface()
			if err := json.Unmarshal(expected, value); err != nil {
				t.Fatal(err)
			}
			assertContractJSON(t, marshalContract(t, value), expected)
		}
		return
	}
	type methods struct{ as, from, merge reflect.Method }
	var helpers []methods
	ptr := reflect.PointerTo(typ)
	for i := range typ.NumMethod() {
		m := typ.Method(i)
		if variant, ok := strings.CutPrefix(m.Name, "As"); ok {
			from, hasFrom := ptr.MethodByName("From" + variant)
			merge, hasMerge := ptr.MethodByName("Merge" + variant)
			if !hasFrom && !hasMerge && variant == "InputPart" && typ == reflect.TypeFor[Part]() {
				continue // SDK convenience accessor, outside the generated branches.
			}
			if !hasFrom || !hasMerge {
				t.Fatalf("%v lacks From%s or Merge%s", typ, variant, variant)
			}
			helpers = append(helpers, methods{m, from, merge})
		}
	}
	branches := s.schema.branches()
	if len(branches) != len(helpers) {
		t.Fatalf("%v: %d schema branches, %d typed helpers", typ, len(branches), len(helpers))
	}
	for i, branch := range branches {
		// Match $ref branches by their concrete type first, then by the index
		// of an inline branch in the raw schema, as oapi-codegen names them.
		name := branch.Ref[strings.LastIndexByte(branch.Ref, '/')+1:]
		name = strings.TrimSuffix(strings.TrimSuffix(name, "-Input"), "-Output")
		index := slices.IndexFunc(helpers, func(m methods) bool {
			if name != "" {
				return strings.EqualFold(m.as.Type.Out(0).Name(), name) || strings.EqualFold(m.as.Name, "As"+name)
			}
			return strings.HasSuffix(m.as.Name, fmt.Sprint(i))
		})
		if index < 0 {
			t.Fatalf("%v lacks a typed helper for branch %d %s", typ, i, name)
		}
		m := helpers[index]
		t.Run(strings.TrimPrefix(m.as.Name, "As"), func(t *testing.T) {
			expected := marshalContract(t, s.sample(t, branch, 0))
			value := reflect.New(m.as.Type.Out(0))
			if err := json.Unmarshal(expected, value.Interface()); err != nil {
				t.Fatal(err)
			}
			writerInput := reflect.New(value.Elem().Type()).Elem()
			writerInput.Set(value.Elem())
			field := s.schema.Discriminator.PropertyName
			tags := 0
			for _, target := range s.schema.Discriminator.Mapping {
				if target == branch.Ref {
					tags++
				}
			}
			if field != "" && tags <= 1 {
				// Each unambiguous writer supplies its tag. A shared variant
				// requires a particular tag from the caller.
				for i := range writerInput.NumField() {
					if strings.Split(writerInput.Type().Field(i).Tag.Get("json"), ",")[0] == field {
						writerInput.Field(i).SetZero()
					}
				}
			}
			for _, set := range []reflect.Method{m.from, m.merge} {
				state := reflect.New(typ)
				if err := set.Func.Call([]reflect.Value{state, writerInput})[0]; !err.IsNil() {
					t.Fatalf("%s: %v", set.Name, err.Interface())
				}
				assertContractJSON(t, marshalContract(t, state.Interface()), expected)
			}
			reader := reflect.New(typ)
			if err := json.Unmarshal(expected, reader.Interface()); err != nil {
				t.Fatal(err)
			}
			body := m.as.Func.Call([]reflect.Value{reader.Elem()})
			if !body[1].IsNil() {
				t.Fatal(body[1].Interface())
			}
			assertContractJSON(t, marshalContract(t, body[0].Interface()), expected)
			if field != "" {
				selectBranch := reader.MethodByName("ValueByDiscriminator")
				if !selectBranch.IsValid() {
					t.Fatalf("%v lacks discriminator dispatch", typ)
				}
				result := selectBranch.Call(nil)
				if !result[1].IsNil() || result[0].Elem().Type() != value.Elem().Type() {
					t.Fatalf("got %v, %v, expected %v", result[0].Interface(), result[1].Interface(), value.Elem().Type())
				}
				assertContractJSON(t, marshalContract(t, result[0].Interface()), expected)
			}
		})
	}
	if field := s.schema.Discriminator.PropertyName; field != "" {
		reader := reflect.New(typ)
		invalid := marshalContract(t, map[string]string{field: "invalid-contract-tag"})
		if err := json.Unmarshal(invalid, reader.Interface()); err != nil {
			t.Fatal(err)
		}
		if result := reader.MethodByName("ValueByDiscriminator").Call(nil); result[1].IsNil() {
			t.Fatal("ValueByDiscriminator accepted an unknown tag")
		}
	}
}

func marshalContract(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func assertContractJSON(t *testing.T, got, want []byte) {
	t.Helper()
	// Compare the entire JSON value with exact numbers and spelling, ignoring
	// serialization's irrelevant object member order.
	decode := func(raw []byte) any {
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber()
		var value any
		if err := d.Decode(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	if !reflect.DeepEqual(decode(got), decode(want)) {
		t.Fatalf("wire JSON mismatch\n got %s\nwant %s", got, want)
	}
}

func (s unionCase) checkRunItemWindow(t *testing.T) {
	t.Helper()
	for _, branch := range s.schema.branches() {
		fields := s.sample(t, branch, 0).(map[string]any)
		run := fields["run"].(map[string]any)
		check := func(view ReadView) {
			t.Helper()
			var window RunItemWindow
			if err := json.Unmarshal(marshalContract(t, fields), &window); err != nil {
				t.Fatal(err)
			}
			if window.View != view || len(window.Items) != 1 || !window.Complete {
				t.Fatalf("lost Run Items window fields: %+v", window)
			}
			if view == "" {
				if window.Run == nil || window.Run.ID != run["id"] || window.RunCompact != nil {
					t.Fatal("unfiltered RunItems lost its detailed Run")
				}
			} else {
				next, ok := window.NextAfter.Get()
				if window.RunCompact == nil || window.RunCompact.ID != run["id"] || window.Run != nil || !ok || next != 19 {
					t.Fatal("ItemPage lost its compact Run or ordinal continuation")
				}
			}
		}
		if _, projected := fields["view"]; projected {
			fields["next_after"] = 19
			for _, view := range []ReadView{ReadViewCompact, ReadViewDetailed} {
				fields["view"] = view
				check(view)
			}
		} else {
			check("")
		}
	}
}
