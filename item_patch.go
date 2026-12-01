package a13n

import (
	"encoding/json"
	"fmt"
	"maps"

	"github.com/converge-ai-labs/a13n-sdk-go/internal/wire/sessionstream"
)

type ItemPatch = sessionstream.ItemPatch
type ItemChange = sessionstream.ItemChange
type ItemCreation = sessionstream.ItemCreation
type ItemUpdate = sessionstream.ItemUpdate
type ItemFields = sessionstream.ItemFields
type ItemAppend = sessionstream.ItemAppend

// ApplyItemPatch returns the changed items in order of their first change in
// the patch. It does not modify items; callers can merge the result into their
// display map after success. A nil patch is a no-op. Unchanged values are shared.
func ApplyItemPatch(items map[string]Item, patch *ItemPatch) ([]Item, error) {
	if patch == nil {
		return nil, nil
	}
	var changed []Item
	indices := make(map[string]int)
	for _, change := range patch.Changes {
		value, err := change.ValueByDiscriminator()
		if err != nil {
			return nil, fmt.Errorf("a13n: invalid item patch: %w", err)
		}
		var item Item
		switch c := value.(type) {
		case ItemCreation:
			item = c.Item
		case ItemUpdate:
			if index, ok := indices[c.ID]; ok {
				item = changed[index]
			} else if previous, ok := items[c.ID]; ok {
				item = previous
			} else {
				return nil, fmt.Errorf("a13n: item patch has no base for %q", c.ID)
			}
			item, err = applyItemUpdate(item, c)
			if err != nil {
				return nil, fmt.Errorf("a13n: patch item %q: %w", c.ID, err)
			}
		}
		if item.ID == "" {
			return nil, fmt.Errorf("a13n: item patch has no item ID")
		}
		if index, ok := indices[item.ID]; ok {
			changed[index] = item
		} else {
			indices[item.ID] = len(changed)
			changed = append(changed, item)
		}
	}
	return changed, nil
}

func applyItemUpdate(item Item, change ItemUpdate) (Item, error) {
	if fields := change.Fields; fields != nil {
		if fields.Kind != nil {
			item.Kind = *fields.Kind
		}
		if fields.State != nil {
			item.State = *fields.State
		}
		if fields.LastStreamID != nil {
			item.LastStreamID = *fields.LastStreamID
		}
		if fields.EndedAt.IsSet() {
			item.EndedAt = fields.EndedAt
		}
	}
	content := make(map[string]JSONValue, len(item.Content))
	maps.Copy(content, item.Content)
	var refs map[string]ContentRef
	if item.ContentRefs != nil {
		refs = maps.Clone(*item.ContentRefs)
	}
	if change.Set != nil {
		for key, value := range *change.Set {
			content[key] = value
			delete(refs, key)
		}
	}
	if change.Unset != nil {
		for _, key := range *change.Unset {
			delete(content, key)
			delete(refs, key)
		}
	}
	if change.Append != nil {
		for _, suffix := range *change.Append {
			if len(suffix.Path) == 0 {
				return Item{}, fmt.Errorf("append path is empty")
			}
			key := suffix.Path[0]
			if _, truncated := refs[key]; truncated {
				continue
			}
			value, err := appendItemText(content[key], suffix.Path[1:], suffix.Text)
			if err != nil {
				return Item{}, fmt.Errorf("append at %v: %w", suffix.Path, err)
			}
			content[key] = value
		}
	}
	item.Content = content
	item.ContentRefs = nil
	if len(refs) > 0 {
		item.ContentRefs = &refs
	}
	return item, nil
}

func appendItemText(value JSONValue, path []string, text string) (JSONValue, error) {
	if len(path) == 0 {
		var base *string
		if err := json.Unmarshal(value, &base); err != nil || base == nil {
			return nil, fmt.Errorf("item patch has no text base")
		}
		return json.Marshal(*base + text)
	}
	var object map[string]JSONValue
	if err := json.Unmarshal(value, &object); err != nil || object == nil {
		return nil, fmt.Errorf("item patch has no text base")
	}
	next, err := appendItemText(object[path[0]], path[1:], text)
	if err != nil {
		return nil, err
	}
	object[path[0]] = next
	return json.Marshal(object)
}
