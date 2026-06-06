package classify

import (
	"testing"

	"google.golang.org/protobuf/types/known/structpb"
)

// mustStruct builds a *structpb.Struct from a Go map or fails the test. Values
// may be scalars, nested maps, or slices — structpb.NewStruct mirrors JSON.
func mustStruct(t *testing.T, m map[string]any) *structpb.Struct {
	t.Helper()
	s, err := structpb.NewStruct(m)
	if err != nil {
		t.Fatalf("build struct from %v: %v", m, err)
	}
	return s
}

func TestClassify(t *testing.T) {
	cases := []struct {
		name string
		in   *structpb.Struct
		want Paradigm
	}{
		// --- RELATIONAL: flat, all-scalar (1NF tuples) ---
		{
			name: "flat all-scalar",
			in:   mustStruct(t, map[string]any{"name": "ada", "age": 36, "active": true}),
			want: Relational,
		},
		{
			name: "null value is a scalar",
			in:   mustStruct(t, map[string]any{"name": "ada", "deleted_at": nil}),
			want: Relational,
		},
		{
			name: "string containing JSON stays relational (we don't parse strings)",
			in:   mustStruct(t, map[string]any{"blob": `{"a":1,"b":[2,3]}`}),
			want: Relational,
		},
		{
			name: "nil payload is relational (degenerate)",
			in:   nil,
			want: Relational,
		},
		{
			name: "fully empty payload is relational (degenerate)",
			in:   mustStruct(t, map[string]any{}),
			want: Relational,
		},

		// --- DOCUMENT: any nested object or array (violates 1NF atomicity) ---
		{
			name: "nested object",
			in:   mustStruct(t, map[string]any{"name": "ada", "address": map[string]any{"city": "London"}}),
			want: Document,
		},
		{
			name: "nested EMPTY object is still object-typed",
			in:   mustStruct(t, map[string]any{"name": "ada", "meta": map[string]any{}}),
			want: Document,
		},
		{
			name: "array of scalars",
			in:   mustStruct(t, map[string]any{"tags": []any{"a", "b", "c"}}),
			want: Document,
		},
		{
			name: "array of objects",
			in:   mustStruct(t, map[string]any{"items": []any{map[string]any{"sku": "x"}}}),
			want: Document,
		},
		{
			name: "empty array is still array-typed",
			in:   mustStruct(t, map[string]any{"tags": []any{}}),
			want: Document,
		},
		{
			name: "scalars plus one nested value tips to document",
			in:   mustStruct(t, map[string]any{"id": 1, "name": "ada", "roles": []any{"admin"}}),
			want: Document,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Classify(tc.in); got != tc.want {
				t.Errorf("Classify() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestValid(t *testing.T) {
	valid := []string{"relational", "document"}
	for _, s := range valid {
		if !Valid(s) {
			t.Errorf("Valid(%q) = false, want true", s)
		}
	}
	invalid := []string{"", "vector", "time-series", "Relational", "sql"}
	for _, s := range invalid {
		if Valid(s) {
			t.Errorf("Valid(%q) = true, want false", s)
		}
	}
}
