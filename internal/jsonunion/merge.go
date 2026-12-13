// Package jsonunion implements merges for generated JSON union variants.
package jsonunion

import (
	"bytes"
	"encoding/json"

	"github.com/oapi-codegen/runtime"
)

// Merge overlays objects and replaces other JSON values. The code generator's
// runtime merge operates only on objects and silently loses scalar/array values.
// A generated branch has already been serialized before calling Merge.
func Merge(previous, patch json.RawMessage) (json.RawMessage, error) {
	if !bytes.HasPrefix(bytes.TrimSpace(previous), []byte{'{'}) ||
		!bytes.HasPrefix(bytes.TrimSpace(patch), []byte{'{'}) {
		return patch, nil
	}
	return runtime.JSONMerge(previous, patch)
}
