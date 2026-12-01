package a13n_test

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/converge-ai-labs/a13n-sdk-go"
)

func TestApplyItemPatchVectors(t *testing.T) {
	data, err := os.ReadFile("contract/fixtures/item-patches.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors []struct {
		FullContent bool                              `json:"full_content"`
		Steps       []struct{ Patch *a13n.ItemPatch } `json:"steps"`
		Items       []a13n.Item                       `json:"items"`
	}
	if err := json.Unmarshal(data, &vectors); err != nil {
		t.Fatal(err)
	}
	if len(vectors) == 0 {
		t.Fatal("empty item patch fixture")
	}
	for _, v := range vectors {
		name := "compact"
		if v.FullContent {
			name = "full"
		}
		t.Run(name, func(t *testing.T) {
			// Serialize each possible reconnect base before applying the remaining patches.
			base := map[string]a13n.Item{}
			for cut := 0; cut <= len(v.Steps); cut++ {
				items := decode[map[string]a13n.Item](t, encode(t, base))
				for _, step := range v.Steps[cut:] {
					applyPatch(t, items, step.Patch)
				}
				want := make(map[string]a13n.Item, len(v.Items))
				for _, item := range v.Items {
					want[item.ID] = item
				}
				if got, expected := canonicalJSON(t, items), canonicalJSON(t, want); !reflect.DeepEqual(got, expected) {
					t.Fatalf("cut %d: got %s; want %s", cut, encode(t, items), encode(t, want))
				}
				if cut < len(v.Steps) {
					applyPatch(t, base, v.Steps[cut].Patch)
				}
			}
		})
	}
}

func TestApplyItemPatchOrderedUpdatesAndContentRefs(t *testing.T) {
	items := decode[map[string]a13n.Item](t, []byte(`{"a":{"id":"a","state":"in_progress","content":{"text":"preview","drop":"old","null":null,"nested":{"part":"a"}},"content_refs":{"text":{},"drop":{}}}}`))
	before := string(encode(t, items))
	patch := decode[a13n.ItemPatch](t, []byte(`{"changes":[
		{"op":"update","id":"a","fields":{"state":"waiting","ended_at":null},"append":[{"path":["text"],"text":"ignored"},{"path":["nested","part"],"text":"b"}]},
		{"op":"create","item":{"id":"b","content":{"text":"new"}}},
		{"op":"update","id":"a","set":{"text":"complete","drop":"new"},"unset":["drop"],"append":[{"path":["text"],"text":"+"}]},
		{"op":"update","id":"b","append":[{"path":["text"],"text":"!"}]}
	]}`))
	got, err := a13n.ApplyItemPatch(items, &patch)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "a" || got[1].ID != "b" || got[0].State != a13n.ItemStateWaiting || !got[0].EndedAt.IsNull() || got[0].ContentRefs != nil || string(encode(t, got[0].Content)) != `{"nested":{"part":"ab"},"null":null,"text":"complete+"}` || string(got[1].Content["text"]) != `"new!"` {
		t.Fatalf("unexpected changes: %s", encode(t, got))
	}
	if string(encode(t, items)) != before {
		t.Fatal("changed the caller's baseline")
	}
	for _, tc := range []struct{ id, path, reason string }{
		{"absent", `[]`, "no base"},
		{"a", `[]`, "path is empty"},
		{"a", `["null"]`, "no text base"},
		{"a", `["missing","part"]`, "no text base"},
	} {
		patch := decode[a13n.ItemPatch](t, []byte(`{"changes":[{"op":"update","id":"`+tc.id+`","append":[{"path":`+tc.path+`,"text":"x"}]}]}`))
		if got, err := a13n.ApplyItemPatch(items, &patch); got != nil || err == nil || !strings.Contains(err.Error(), tc.reason) {
			t.Fatalf("expected %s, got %v: %v", tc.reason, got, err)
		}
	}
	if got, err := a13n.ApplyItemPatch(items, nil); len(got) != 0 || err != nil {
		t.Fatalf("nil patch: %v %v", got, err)
	}
}

func applyPatch(t *testing.T, items map[string]a13n.Item, patch *a13n.ItemPatch) {
	t.Helper()
	changed, err := a13n.ApplyItemPatch(items, patch)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range changed {
		items[item.ID] = item
	}
}

func encode(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func decode[T any](t *testing.T, data []byte) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func canonicalJSON(t *testing.T, items map[string]a13n.Item) map[string]any {
	t.Helper()
	out := make(map[string]any, len(items))
	for key, item := range items {
		out[key] = decode[any](t, encode(t, item))
	}
	return out
}
