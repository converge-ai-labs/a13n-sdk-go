package a13n

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/converge-ai-labs/a13n-sdk-go/internal/wire"
)

func checkProjectedUnions(t *testing.T, cases map[string]unionCase) {
	t.Helper()
	take := func(path string) unionCase {
		t.Helper()
		s, ok := cases[path]
		if !ok {
			t.Fatalf("registered projection not found in the contract: %s", path)
		}
		delete(cases, path)
		return s
	}
	component := "openapi/components/schemas/"
	for _, test := range []struct {
		path  string
		typ   any
		field string
	}{
		{"PriceComponent-Input", PriceComponent{}, "price"},
		{"PriceTier-Input", PriceTier{}, "price"},
		{"UsageLimits-Input", UsageLimits{}, "cost_limit"},
	} {
		s := take(component + test.path + "/properties/" + test.field)
		t.Run(test.path, func(t *testing.T) {
			root := s.defs[test.path]
			example := s.sample(t, root, 0).(map[string]any)
			for _, choice := range s.schema.branches() {
				example[test.field] = decimalProjectionSample(t, s, choice)
				value := reflect.New(reflect.TypeOf(test.typ)).Interface()
				want := marshalContract(t, example)
				if err := json.Unmarshal(want, value); err != nil {
					t.Fatal(err)
				}
				assertContractJSON(t, marshalContract(t, value), want)
			}
			if test.field == "cost_limit" {
				var limits UsageLimits
				if err := json.Unmarshal([]byte(`{"cost_limit":null}`), &limits); err != nil || !limits.CostLimit.IsNull() {
					t.Fatalf("lost explicit null cost limit: %v", err)
				}
				assertContractJSON(t, marshalContract(t, limits), []byte(`{"cost_limit":null}`))
			}
		})
	}
	var spec struct {
		Paths map[string]struct {
			Get struct{ Parameters []struct{ Name string } }
		}
	}
	readContractJSON(t, "openapi.json", &spec)
	const search = "/api/v1/traces/search"
	for i, parameter := range spec.Paths[search].Get.Parameters {
		var field *string
		params := SearchTracesParams{StartedAfter: time.Unix(1, 0).UTC(), StartedBefore: time.Unix(2, 0).UTC()}
		value := reflect.ValueOf(&params).Elem()
		for j := range value.NumField() {
			if strings.Split(value.Type().Field(j).Tag.Get("form"), ",")[0] == parameter.Name && value.Field(j).Type() == reflect.TypeFor[*string]() {
				field = new(string)
				value.Field(j).Set(reflect.ValueOf(field))
				break
			}
		}
		switch parameter.Name {
		case "min_duration_seconds", "max_duration_seconds", "min_cost_usd", "max_cost_usd":
			s := take(fmt.Sprintf("openapi/paths/%s/get/parameters/%d/schema", search, i))
			t.Run(parameter.Name, func(t *testing.T) {
				if field == nil {
					t.Fatal("decimal projection must expose a string query parameter")
				}
				for _, choice := range s.schema.branches() {
					*field = decimalProjectionSample(t, s, choice)
					req, err := wire.NewSearchTracesRequest("https://fixture.invalid", &params)
					if err != nil || req.URL.Query().Get(parameter.Name) != *field {
						t.Fatalf("decimal query projection lost its exact value: %v", err)
					}
				}
			})
		}
	}
	t.Run("realtime", func(t *testing.T) {
		checkRealtimeProjections(t, take("realtime/server_frames/ready"), take("realtime/$defs/LimitReason"), take("realtime/$defs/MessageInput"))
	})
}

func decimalProjectionSample(t *testing.T, schema unionCase, branch unionSchema) string {
	t.Helper()
	// Service accepts JSON numbers on write but always reads back decimal
	// strings. Go uses that lossless string branch for numeric input too.
	switch branch.Type {
	case "number":
		return string(marshalContract(t, schema.sample(t, branch, 0)))
	case "string":
		return schema.sample(t, branch, 0).(string)
	default:
		t.Fatalf("unexpected decimal branch %q", branch.Type)
		return ""
	}
}

func checkRealtimeProjections(t *testing.T, ready, reason, input unionCase) {
	t.Helper()
	var frames [][]byte
	for _, branch := range ready.schema.branches() {
		frames = append(frames, marshalContract(t, ready.sample(t, branch, 0)))
	}
	for _, branch := range reason.schema.branches() {
		ending := reason.sample(t, reason.defs["Ending"], 0).(map[string]any)
		ending["reason"] = reason.sample(t, branch, 0)
		frames = append(frames, marshalContract(t, ending))
	}
	var inputs []map[string]any
	for _, branch := range input.schema.branches() {
		sample := map[string]any{"type": input.schema.Properties["type"].Const, "text": ""}
		for _, required := range branch.Required {
			sample[required] = input.sample(t, input.schema.Properties[required], 0)
		}
		inputs = append(inputs, sample)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	commands := make(chan []byte, len(inputs))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{realtimeProtocol}})
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.CloseNow()
		for _, frame := range frames {
			if err := conn.Write(ctx, websocket.MessageText, frame); err != nil {
				t.Error(err)
				return
			}
		}
		for range inputs {
			_, raw, err := conn.Read(ctx)
			if err != nil {
				t.Error(err)
				return
			}
			commands <- raw
		}
	}))
	defer server.Close()
	client, err := NewPublicClient(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	sock, err := client.Realtime.Connect(ctx, &RealtimeSessionTicket{Ticket: "fixture-ticket", RunID: "fixture-run", Subprotocol: realtimeProtocol, WebsocketPath: "/api/v1/fixture"})
	if err != nil {
		t.Fatal(err)
	}
	defer sock.Close()
	for _, expected := range frames {
		frame, err := sock.Receive(ctx)
		if err != nil {
			t.Fatal(err)
		}
		assertContractJSON(t, frame.Raw, expected)
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(expected, &fields); err != nil {
			t.Fatal(err)
		}
		// The flat Realtime frame keeps a raw copy, while the supported
		// union fields are also available as ordinary typed members.
		var typed map[string]json.RawMessage
		if err := json.Unmarshal(marshalContract(t, frame), &typed); err != nil {
			t.Fatal(err)
		}
		for name, want := range fields {
			assertContractJSON(t, typed[name], want)
		}
	}
	for _, sample := range inputs {
		text := sample["text"].(string)
		var assets []string
		if source, ok := sample["asset_ids"].([]any); ok {
			for _, asset := range source {
				assets = append(assets, asset.(string))
			}
		}
		if err := sock.Input(ctx, text, assets...); err != nil {
			t.Fatal(err)
		}
		select {
		case got := <-commands:
			assertContractJSON(t, got, marshalContract(t, sample))
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}
