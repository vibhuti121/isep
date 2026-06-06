# ADR 0001 — The ISEP Contract

**Status:** Proposed (pending sign-off on Decisions 1–3)
**Date:** 2026-06-06

The contract is the constitution of the project. Every SDK and every adapter builds against
it. We get it right and version it carefully — more than we invest in any single
implementation.

## Shape

Two contracts in one versioned package, `isep.v1`:

```
isep.v1
├── common.proto    shared types: data envelope, GUID, errors, capabilities
├── client.proto    UPSTREAM:   app SDK ↔ core   (the unified interface)
└── adapter.proto   DOWNSTREAM: core ↔ database plugin (the polyglot boundary)
```

---

## Decision 1 — Carry schemaless data via `google.protobuf.Struct`

**Tension:** protobuf is schema-first, but clients send arbitrary, unformatted data.

**Options considered:**
- (a) `google.protobuf.Struct` — JSON-shaped, holds any nested object without a declared schema.
- (b) `bytes` + a declared encoding (JSON/CBOR) — flexible but opaque.
- (c) `google.protobuf.Any` — typed-but-dynamic; wrong tool (for known type sets, not arbitrary data).

**Decision: (a) `Struct`.** Decisive reason: the Heuristic Router must *inspect the structure*
to classify it (flat? nested? a 512-float array?). `Struct` gives the router a real typed tree
to walk; `bytes` would force it to parse opaque blobs. The contract should make the brain's job
natural.

**Known trade-off:** `Struct` numbers are all `double` (float64), losing the int/float
distinction — relevant for integer time-series timestamps. Mitigation: time-series payloads
carry explicit typing hints, or timestamps travel as a dedicated typed field, not inside the
free-form `Struct`.

```proto
message StoreRequest {
  string collection = 1;
  google.protobuf.Struct data = 2;   // arbitrary JSON-like payload
}
```

## Decision 2 — Intent as separate RPC methods, not an enum

**Decision:** separate RPCs — `Store`, `Fetch`, `Search`, `Delete` — rather than one `Execute`
with an `action` enum. Each gets a precise request/response, clean streaming where it matters
(Search → server-stream), and far better codegen for SDK authors. The "intent marker" concept
is preserved: in gRPC the idiomatic expression of intent *is* the method name. SDKs still expose
a single `client.store()/.fetch()` surface.

## Decision 3 — Dialect-free queries via a reserved predicate tree, EQ-only in v1 slice

Clients send query *intent*, never SQL. We model it as a recursive predicate tree; each adapter
translates the neutral tree into its own dialect.

```proto
message Predicate {
  oneof node {
    Comparison comparison = 1;   // leaf: field OP value
    BoolGroup  group      = 2;   // branch: AND/OR/NOT
  }
}
message Comparison {
  string field = 1;
  enum Op { EQ=0; NEQ=1; GT=2; GTE=3; LT=4; LTE=5; IN=6; CONTAINS=7; }
  Op op = 2;
  google.protobuf.Value value = 3;
}
message BoolGroup {
  enum Logic { AND=0; OR=1; NOT=2; }
  Logic logic = 1;
  repeated Predicate children = 2;
}
```

**Decision:** reserve the full message *shape* now (so new operators are backward-compatible
additions, never breaking changes), but implement only `Fetch-by-GUID` + `EQ` + `AND` for the
vertical slice. Defer `OR`/`CONTAINS`/etc. until an adapter needs them.

---

## Recommended, lower-controversy

- **Plugin handshake:** HashiCorp `go-plugin` pattern — core launches the adapter process; the
  adapter binds a gRPC port and prints address + handshake token on stdout; core connects.
  Language-neutral, handles lifecycle/restart.
- **Adapter service:** `Connect`, `Health`, `Capabilities`, `Store`, `Fetch`, `Search`, `Delete`.
- **Capability negotiation:** adapters return `Capabilities` (`supports_search`,
  `supports_vector`, `supports_transactions`, `supported_ops[]`); core checks before routing so
  unsupported operations degrade/error cleanly instead of crashing deep in a driver.
- **Versioning:** package `isep.v1`; new features = optional fields / new enum values
  (backward-compatible); breaking changes = `isep.v2`.

## Open questions

- Does `Struct`'s float64 number flattening cause real pain for integer timestamps, or does the
  typed-timestamp mitigation fully cover it?
- Is EQ-only too thin even for the slice, or exactly right?
