package git

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

// decodePaginatedArrays decodes the output of `gh api --paginate` for list
// endpoints. gh emits one JSON array per page, concatenated back to back
// (e.g. `[...][...]`), which json.Unmarshal rejects. This decodes each
// successive array and returns all elements in order. Empty or
// whitespace-only input yields an empty slice.
func decodePaginatedArrays[T any](data []byte) ([]T, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	result := []T{}
	for {
		var page []T
		if err := dec.Decode(&page); err != nil {
			if errors.Is(err, io.EOF) {
				return result, nil
			}
			return nil, err
		}
		result = append(result, page...)
	}
}
