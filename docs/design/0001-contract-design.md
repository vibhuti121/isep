# ADR 0001 — The ISEP Contract

**Status:** Decisions 1–3 accepted (2026-06-06). Contract direction frozen; ready to draft `spec/`.
**Date:** 2026-06-06 · **Last updated:** 2026-06-06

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

## Decision 1 — Carry schemaless data via `Struct`, with a typed `exact` escape hatch (Hybrid-1)

**Tension:** protobuf is schema-first, but clients send arbitrary, unformatted data — *and* some
of that data (money, huge IDs, timestamps) cannot survive the JSON number model the router needs.

**Step 1 — how to carry the free-form shape. Options considered:**
- (a) `google.protobuf.Struct` — JSON-shaped, holds any nested object without a declared schema.
- (b) `bytes` + a declared encoding (JSON/CBOR) — flexible but opaque.
- (c) `google.protobuf.Any` — typed-but-dynamic; wrong tool (for known type sets, not arbitrary data).

We keep (a) `Struct`: the Heuristic Router must *inspect the structure* to classify it (flat?
nested? a 512-float array?). `Struct` gives the router a real typed tree to walk; `bytes` would
force it to parse opaque blobs. The contract should make the brain's job natural.

**Step 2 — the fidelity problem `Struct` creates.** `Struct` *is* the JSON data model, and JSON has
only six types (null, boolean, number, string, array, object) with a single `double` number. So a
class of real-world values silently corrupts when carried in `Struct` alone. The exhaustive list
of fidelity-sensitive families (see [Appendix A](#appendix-a--the-fidelity-sensitive-type-taxonomy)):
big integers > 2⁵³, exact decimals/money, special floats (NaN/±Inf), binary, temporal types, and
the int-vs-float distinction itself.

**Decision: Hybrid-1.** Carry the full payload in `Struct` for the router to walk, *and* attach a
sidecar list of `exact` fields that pin the fidelity-critical paths to a lossless, self-describing
representation. The brain reads `data`; storage fidelity comes from `exact`.

```proto
message StoreRequest {
  string collection = 1;
  google.protobuf.Struct data = 2;     // full tree — the router walks this to classify
  repeated TypedField exact = 3;       // escape hatch: fidelity-critical fields, addressed by path
}

message TypedField {
  string path = 1;          // JSONPath into `data`, e.g. "user.balance" or "events[3].ts"
  ExactType type = 2;       // discriminator — EXTENDING THIS is backward-compatible
  string canonical = 3;     // lossless TEXT form (decimal string, base64, RFC3339, ...)

  enum ExactType {
    EXACT_TYPE_UNSPECIFIED = 0;
    INT64                  = 1;   // Family 1 & 6
    UINT64                 = 2;
    BIGINT                 = 3;   // arbitrary-precision integer
    DECIMAL                = 4;   // Family 2 — exact decimal / money
    FLOAT_SPECIAL          = 5;   // Family 3 — "NaN" | "Infinity" | "-Infinity"
    BYTES                  = 6;   // Family 4 — base64 in `canonical`
    TIMESTAMP              = 7;   // Family 5 — RFC3339 with offset
    DATE                   = 8;
    DURATION               = 9;
    UUID                   = 10;  // canonical hex form; stored as bytes downstream
    // future: GEO_POINT = 11, INTERVAL = 12, ... added without breaking the contract
  }
}
```

**Why `canonical` is a single text field, not a typed `oneof` (the key sub-decision):**

| | (a) single `string canonical` *(chosen)* | (b) `oneof { int64; bytes; string }` |
|---|---|---|
| Add a new type | one new enum constant — message untouched | may require editing the `oneof` → modifies a closed type |
| Hardest families (decimal, NaN, timestamp) | text *is* their lossless form already | fall into the string slot anyway — no benefit |
| Helps | uniform for all types | only `int64` and `bytes` |
| Open/closed | airtight: extension never touches the message | violated when a new shape fits no slot |
| Cost | one parse step per field (a `decode()` choke point) | native slots; marginally faster for ints |

Decisive reason: for the data that matters most, **text is the canonical lossless form, not a
compromise** — the same way Java's exact-decimal answer is `new BigDecimal("0.1")` (string in),
while `new BigDecimal(0.1)` (double in) re-imports the float error. `BigInteger`, `OffsetDateTime`,
and NaN (which has no number literal) tell the same story. Option (b)'s native slots only help the
two *easiest* families while leaving the message open to modification. We accept (a)'s one
trade-off — no compile-time guard that a `DECIMAL`'s text is well-formed — by centralizing
parsing in a single factory (`decode(TypedField)`) that the conformance suite tests directly.
The native-slot optimization is recorded as a possible **`isep.v2`** change if profiling ever
justifies it (see [Deferred & future work](#deferred--future-work)).

**Resolves the prior float64 open question:** the int-vs-float ambiguity (`5` vs `5.0` both become
`double` in `Struct`) and integer time-series timestamps are now handled by tagging those paths
`INT64` in `exact`, rather than by ad-hoc time-series typing hints.

## Decision 2 — Intent as separate RPC methods, not an `Execute` enum

**Status: ACCEPTED 2026-06-06.**

**Tension:** clients send an "intent marker" (store/fetch/search/delete). Two ways to encode it
in gRPC: separate RPC methods, or one `Execute(Request)` with an `action` enum field.

**Options considered:**
- (A) **Separate RPCs** — `Store`, `Fetch`, `Search`, `Delete`, each its own method.
- (B) **Single `Execute`** + `action` enum, one request message covering every action's fields.

| | (A) Separate RPCs *(chosen)* | (B) `Execute` + action enum |
|---|---|---|
| Per-action type safety | each request carries only its own fields; illegal combos uncompilable | one god-request; most fields null per call; errors at runtime |
| Streaming | each method picks unary vs stream (Store=ack, Search=server-stream) | one method can't be both → forced compromise |
| SDK codegen | `client.store()/.fetch()/.search()` generated free in every language | one `execute()`; per-language wrappers hand-written |
| Evolution | each message versions independently | shared request → coupled changes |
| Observability | per-method metrics/tracing/auth out of the box | must inspect payload to tell read from write |
| Service surface | larger (4 method pairs); new intent = new RPC | tiny, stable; new intent = new enum value |

**Decision: (A) separate RPCs.** Decisive tie-breaker: **streaming.** `Search` returning a result
stream while `Store` returns a one-shot ack is fundamental to ISEP, and only separate methods can
express both. (B) optimizes a small, stable service signature — the thing that doesn't matter — at
the cost of type safety, streaming, and SDK ergonomics, which do. The "intent marker" concept is
preserved: in gRPC the idiomatic expression of intent *is* the method name. SDKs still present a
single `client.store()/.fetch()/.search()` surface, so upstream DX is identical — the difference is
that ergonomics comes free from codegen (A) vs. hand-maintained per language (B).

**Known trade-off:** more surface in the `.proto`, and adding a future intent (e.g. `Aggregate`) is
a new RPC (backward-compatible, but touches the service def and regenerates SDKs). Shared fields
(`collection`, GUID, auth) factored into a shared `RequestHeader` embedded in each request.

## Decision 3 — Dialect-free queries via a reserved predicate tree; EQ + AND in v1 slice

**Status: ACCEPTED 2026-06-06.**

Clients send query *intent*, never SQL. **How** to carry that intent dialect-free:

**Options considered:**
- (1) **Recursive predicate tree** — `Comparison` leaves (`field OP value`) under `BoolGroup`
  branches (`AND/OR/NOT`); arbitrary nesting. Composite pattern; each adapter tree-walks → dialect.
- (2) **Flat equality list** — `map<field,value>`, implicitly AND-ed, EQ-only.
- (3) **Query string / mini-DSL** — text expression each adapter parses.

| | (1) Predicate tree *(chosen)* | (2) Flat eq-list | (3) Query string |
|---|---|---|---|
| Expressiveness | full: nesting, OR, NOT, ranges, IN | AND-of-equals only | full |
| Dialect-free | ✅ neutral tree | ✅ | ❌ reintroduces a query language — violates ISEP's founding principle |
| Future-proof | ✅ new ops = new enum values | ❌ growing = breaking change | ⚠️ grammar churn |
| Translation | tree-walk (visitor) per adapter | trivial | every SDK+adapter needs a parser; injection surface |
| Cost | most upfront design | least | deceptively high (parsers) |

**Decision: (1) predicate tree.** Only option that is *both* dialect-free (rules out 3) and
future-proof (rules out 2). We reserve the full message shape now so new operators are
backward-compatible additions — same open/closed move as Decision 1.

**v1 slice scope (ACCEPTED):** implement **fetch-by-GUID + `EQ` + `AND`** only. Everything else
(`OR`, `NOT`, `GT/GTE/LT/LTE`, `IN`, `CONTAINS`) is reserved in the proto but deferred. Rationale:
the slice must *prove the core thesis* — a client query with zero SQL emerging as real Postgres —
which GUID-only would not exercise; EQ+AND lights up the translation path at minimal cost.
**Note:** predicate *values* hit the same fidelity problem as `store` data, so `TypedField`/`exact`
semantics (Decision 1) apply to comparison values too (e.g. `fetch where id = 9007199254740993`).

We model it as a recursive predicate tree; each adapter translates the neutral tree into its own
dialect.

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

As above: reserve the full message *shape* now (so new operators are backward-compatible
additions, never breaking changes), but implement only `Fetch-by-GUID` + `EQ` + `AND` for the
vertical slice. Defer `OR`/`CONTAINS`/etc. until an adapter needs them. `value` carries the same
fidelity guarantees as `store` data — comparison values use `TypedField`/`exact` semantics
(Decision 1) when they exceed the JSON number model.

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

- ~~Does `Struct`'s float64 number flattening cause real pain for integer timestamps?~~
  **Resolved by Decision 1 (Hybrid-1):** tag the path `INT64` in `exact`.
- Is EQ-only too thin even for the slice, or exactly right?
- `path` syntax: do we commit to a JSONPath subset now, or define a minimal dotted-path grammar
  (`a.b[3].c`) and grow it? (Leaning minimal-now; see deferred work.)

---

## Appendix A — the fidelity-sensitive type taxonomy

The exhaustive list of value families that lose fidelity through `Struct` (the JSON data model),
and therefore the set the `exact` escape hatch exists to cover. Organised so new members slot into
an existing family rather than inventing a new mechanism.

1. **Integers larger than a `double` can hold exactly** — safe only to 2⁵³−1
   (`MAX_SAFE_INTEGER = 9,007,199,254,740,991`); above that, `x + 1 == x` silently. This is why
   protobuf's own JSON mapping emits `int64/uint64/sint64/fixed64/sfixed64` **as strings**.
   *Examples:* Snowflake/Twitter/Discord IDs, bigint primary keys, account numbers.
   → `INT64`, `UINT64`, `BIGINT`.
2. **Exact decimals (the money problem)** — binary float can't represent `0.1`;
   Postgres `NUMERIC` and MongoDB `Decimal128` exist precisely for exact decimal arithmetic.
   *Examples:* currency, tax, interest, lab measurements. → `DECIMAL`.
3. **Special float values** — JSON literally cannot encode `NaN`, `+Infinity`, `−Infinity`
   (prohibited by spec); MongoDB Extended JSON tags them `{"$numberDouble": "NaN"}`.
   → `FLOAT_SPECIAL`.
4. **Binary / byte data** — JSON has no byte type; protobuf base64-encodes `bytes` as strings, but
   base64-in-`Struct` loses *intent* (can't tell a blob from a base64-looking string).
   *Examples:* packed embeddings, file blobs, hashes, keys, UUID/ObjectId as raw bytes.
   → `BYTES`, `UUID`.
5. **Temporal types** — JSON has no date type; as strings they lose sub-second precision
   (Postgres keeps up to 6 fractional digits), timezone/offset, and the date-vs-timestamp-vs-
   duration distinction. Drivers are known to silently truncate timestamp precision.
   → `TIMESTAMP`, `DATE`, `DURATION`.
6. **The int-vs-float distinction itself** — in `Struct`, `5` and `5.0` are both `double`; the
   integer-ness is gone. Breaks integer time-series timestamps and exact counts. → `INT64`.

**Open-to-extension principle:** every future member (geo points, intervals, currency-with-unit,
fixed-point, …) is added as a new `ExactType` enum value carried in the same `string canonical`
field — a backward-compatible addition that never modifies the message. This mirrors the proven
pattern in MongoDB Extended JSON, BSON, and Amazon Ion: keep a walkable JSON tree, tag the
fidelity-critical fields with an explicit type.

---

## Deferred & future work

Conscious deferrals — recorded so a future contributor sees what was left for later and *why*,
not as oversights.

- **Native value slots (`oneof`) for hot-path types** → possible `isep.v2`. If profiling shows
  `string`-parsing of `INT64`/`BYTES` is a real cost at scale, add native slots alongside (not
  replacing) `canonical`. Deferred because text is the lossless form for the hard families anyway
  and uniformity matters more while the contract is young. Decision recorded above.
- **Unknown-`ExactType` handling via capability negotiation.** An adapter built against an older
  enum that receives a newer `ExactType` must reject cleanly (not crash). The mechanism is the
  `Capabilities` RPC (`supported_ops[]`, and a future `supported_exact_types[]`); wire it when the
  second `exact` type ships. Until then, `EXACT_TYPE_UNSPECIFIED` = reject.
- **Centralised `decode(TypedField)` factory as a conformance fixture.** The single parse choke
  point (one rule per enum) is the natural place to enforce fidelity guarantees; the conformance
  suite should exercise each type's round-trip (`encode → wire → decode == original`). Build with
  the conformance kit (M2).
- **`path` grammar.** Start with a minimal dotted/indexed path (`a.b[3].c`); grow toward a
  JSONPath subset only as adapters need it. Avoid committing to full JSONPath in v1.
- **`exact` on the read side.** This ADR specifies `exact` on `StoreRequest` (write fidelity).
  Fetch/Search responses returning preserved types need the symmetric treatment; design alongside
  the Reassembler (M3).
- **Predicate operators beyond EQ/AND** (`OR`, `IN`, `CONTAINS`, ranges) — shape reserved in
  Decision 3, implemented when an adapter needs them.
- **Transport swap.** Plugin boundary is gRPC behind a Go interface so an in-process or alternate
  transport can be added without contract changes.

---

## Sources

Research grounding the Decision 1 type taxonomy:

- [protobuf — ProtoJSON format mapping](https://protobuf.dev/programming-guides/proto3/#json)
  (int64/uint64 → JSON string; bytes → base64 string)
- [MDN — `Number.MAX_SAFE_INTEGER`](https://developer.mozilla.org/en-US/docs/Web/JavaScript/Reference/Global_Objects/Number/MAX_SAFE_INTEGER)
  (2⁵³−1 exact-integer boundary)
- [MongoDB — Extended JSON (v2)](https://www.mongodb.com/docs/manual/reference/mongodb-extended-json/)
  (type-tagged representation; the open/closed pattern reference)
- [JSON vs. Infinity and NaN values](https://medium.com/@tihomir.manushev/json-vs-infinity-and-nan-values-ec817d523516)
  (special floats prohibited by the JSON spec)
- [PostgreSQL — NUMERIC data type](https://vela.simplyblock.io/postgresql/tutorial/numeric/)
  (exact decimal, up to 131,072 integer digits)
- [PostgreSQL — Date/Time types](https://www.postgresql.org/docs/current/datatype-datetime.html)
  (fractional-second precision 0–6)
- [node-postgres #1207 — timestamp precision](https://github.com/brianc/node-postgres/issues/1207)
  (drivers silently truncating temporal precision)
