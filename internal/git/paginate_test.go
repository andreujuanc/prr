package git

import (
	"reflect"
	"testing"
)

type paginateItem struct {
	ID int `json:"id"`
}

func TestDecodePaginatedArrays(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  []paginateItem
	}{
		{
			name:  "single array",
			input: `[{"id":1},{"id":2}]`,
			want:  []paginateItem{{ID: 1}, {ID: 2}},
		},
		{
			name:  "concatenated arrays without whitespace",
			input: `[{"id":1},{"id":2}][{"id":3}]`,
			want:  []paginateItem{{ID: 1}, {ID: 2}, {ID: 3}},
		},
		{
			name:  "concatenated arrays with newlines and whitespace",
			input: "[{\"id\":1}]\n[{\"id\":2}]  \n\t[{\"id\":3}]\n",
			want:  []paginateItem{{ID: 1}, {ID: 2}, {ID: 3}},
		},
		{
			name:  "empty page in the middle",
			input: `[{"id":1}][][{"id":2}]`,
			want:  []paginateItem{{ID: 1}, {ID: 2}},
		},
		{
			name:  "empty input",
			input: "",
			want:  []paginateItem{},
		},
		{
			name:  "whitespace-only input",
			input: " \n\t\n",
			want:  []paginateItem{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := decodePaginatedArrays[paginateItem]([]byte(tt.input))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got == nil {
				t.Fatalf("expected non-nil slice, got nil")
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestDecodePaginatedArraysMalformed(t *testing.T) {
	inputs := []string{
		`[{"id":1}`,
		`[{"id":1}][{"id":`,
		`{"id":1}`,
		`[{"id":1}] garbage`,
		`[{"id":"not-a-number"}]`,
	}

	for _, input := range inputs {
		if _, err := decodePaginatedArrays[paginateItem]([]byte(input)); err == nil {
			t.Errorf("expected error for input %q, got nil", input)
		}
	}
}
