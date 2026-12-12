package a13n

import (
	"context"
	"encoding/json"
	"errors"
	"iter"
	"time"
)

// Page is one cursor page. A non-nil NextCursor is authoritative even when
// Items is empty. Other fields are populated only by endpoints that return them.
type Page[T any] struct {
	Items              []T                           `json:"items"`
	NextCursor         *string                       `json:"next_cursor"`
	PreviousCursor     *string                       `json:"previous_cursor,omitempty"`
	Total              *int                          `json:"total,omitempty"`
	TotalCount         *int                          `json:"total_count,omitempty"`
	Status             *string                       `json:"status,omitempty"`
	View               *ReadView                     `json:"view,omitempty"`
	OmittedSections    []string                      `json:"omitted_sections,omitempty"`
	Unavailable        json.RawMessage               `json:"unavailable,omitempty"`
	Summary            json.RawMessage               `json:"summary,omitempty"`
	CollectedAt        *time.Time                    `json:"collected_at,omitempty"`
	Available          *bool                         `json:"available,omitempty"`
	PricingStatusByKey Opt[map[string]PricingStatus] `json:"pricing_status_by_key,omitzero"`
}

// ErrRepeatedCursor prevents a server response from looping All indefinitely.
var ErrRepeatedCursor = errors.New("a13n: server repeated a pagination cursor")

func iteratePages[T any](ctx context.Context, first *string, fetch func(context.Context, *string) (*Page[T], error)) iter.Seq2[T, error] {
	return func(yield func(T, error) bool) {
		var zero T
		seen := make(map[string]struct{})
		for cursor := first; ; {
			if err := ctx.Err(); err != nil {
				yield(zero, err)
				return
			}
			if cursor != nil {
				if _, exists := seen[*cursor]; exists {
					yield(zero, ErrRepeatedCursor)
					return
				}
				seen[*cursor] = struct{}{}
			}
			page, err := fetch(ctx, cursor)
			if err != nil {
				yield(zero, err)
				return
			}
			if page == nil {
				yield(zero, ErrProtocol)
				return
			}
			for _, item := range page.Items {
				if !yield(item, nil) {
					return
				}
			}
			if page.NextCursor == nil {
				return
			}
			cursor = page.NextCursor
		}
	}
}
