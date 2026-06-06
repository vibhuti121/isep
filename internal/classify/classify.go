// Package classify is the router brain: it inspects a payload's STRUCTURE and
// decides which storage paradigm (and therefore which engine) should hold it.
//
// This is the real Strategy implementation that replaces the walking-skeleton's
// staticRouter — analogous to plugging a real Comparator into a sort that
// previously always returned 0.
//
// v1 rule (two engines only — Postgres + MongoDB):
//
//	top-level object, EVERY value is a scalar  → RELATIONAL  → Postgres
//	ANY top-level value is an object or array  → DOCUMENT    → MongoDB
//
// The decision keys off each value's JSON *type*, never its cardinality or
// contents (confirmed against schema-inference / 1NF normalization practice):
//
//   - A flat object of scalars is literally a First-Normal-Form tuple → relational.
//   - A nested object or an array is a repeating/composite group that violates
//     1NF atomicity → document. This holds even when EMPTY: a value of `{}` or
//     `[]` is still object/array-typed, so it routes to document. The shape is
//     the signal, not the current contents.
//   - `null` is an allowed atomic (NULLable) scalar → does NOT trigger document.
//   - A STRING that happens to contain JSON (e.g. "{\"a\":1}") is structurally a
//     scalar string — we do NOT parse string values — so it stays relational.
//   - A fully empty payload `{}` (no fields at all) has nothing non-scalar, so it
//     is RELATIONAL (degenerate). With only one sample we cannot do better; a
//     future multi-sample classifier could mark it indeterminate.
//
// SEAM (M4): vector (uniform high-dimension float array) and time-series
// (timestamp + metrics) paradigms are NOT detected here yet — there are no
// engines for them. They will slot in as additional Paradigm values + rules
// before the array→Document branch. See classifyValue.
//
// SEAM (M3): classification is per-RECORD-shape but routing granularity is
// per-COLLECTION (the caller persists collection→engine). Splitting a single
// record's fields across engines (shred) is M3 and lives in the core, not here.
package classify

import "google.golang.org/protobuf/types/known/structpb"

// Paradigm is the structural category a payload routes to. Its string value is
// the engine key the core uses to look up the adapter, so keep these stable.
type Paradigm string

const (
	// Relational — flat, all-scalar object (1NF tuple). Engine: Postgres.
	Relational Paradigm = "relational"
	// Document — contains nested objects/arrays. Engine: MongoDB.
	Document Paradigm = "document"
	// Vector / TimeSeries are reserved for M4 (no engines yet) — see package doc.
)

// Valid reports whether s names a paradigm this build can route to. Used to
// validate the client's attributes["paradigm"] override before trusting it.
func Valid(s string) bool {
	switch Paradigm(s) {
	case Relational, Document:
		return true
	default:
		return false
	}
}

// Classify returns the paradigm for a payload using the v1 rule above. A nil or
// empty payload is Relational (degenerate) — see package doc.
func Classify(data *structpb.Struct) Paradigm {
	for _, v := range data.GetFields() {
		if classifyValue(v) == Document {
			return Document
		}
	}
	return Relational
}

// classifyValue categorizes ONE top-level value. Only objects and arrays are
// non-relational; every scalar kind (string/number/bool/null) is relational.
//
// SEAM (M4): a *structpb.Value_ListValue of uniform high-dimension floats would
// branch to a future Vector paradigm here, BEFORE falling through to Document.
func classifyValue(v *structpb.Value) Paradigm {
	switch v.GetKind().(type) {
	case *structpb.Value_StructValue, *structpb.Value_ListValue:
		return Document
	default:
		// StringValue, NumberValue, BoolValue, NullValue, and nil — all scalar.
		return Relational
	}
}
