# ISEP — 6-Month Roadmap

Start: **2026-06-06** · Target public launch: **2026-12**

Each milestone is ~1 month and has a matching [GitHub milestone](../../milestones) so progress
is visible and checkable. The guiding principle: **build the spine first (vertical slice),
then widen it.**

---

## M1 — Vertical Slice Foundations · due 2026-07-06
Prove the architecture end-to-end with the thinnest possible path.
- [ ] `spec/`: first-draft protobuf — `common`, `client` (upstream), `adapter` (downstream)
- [ ] `core/`: Go skeleton — contracts, model, in-memory adapter, engine (store/fetch fan-out)
- [ ] `core/`: plugin host (out-of-process gRPC, go-plugin-style handshake)
- [ ] `adapters/postgres/`: out-of-process Postgres adapter (Store + Fetch-by-GUID)
- [ ] `sdks/python/`: thin client (`store`, `fetch`)
- [ ] `examples/`: Python stores a record → core → Postgres → fetch reassembles it
- **Done when:** a Python script does `store()`/`fetch()` with zero SQL, zero DB names.

## M2 — Contract v1 + Conformance Kit · due 2026-08-06
Stabilize the contract and make adapters self-certifying.
- [ ] Freeze `isep.v1` (Struct envelope, separate RPCs, predicate tree shape)
- [ ] `conformance/`: portable suite every adapter must pass
- [ ] Postgres adapter passes conformance
- [ ] Fetch by predicate (`EQ`, `AND`)
- [ ] Error model + capability negotiation
- [ ] CONTRIBUTING.md + adapter authoring guide

## M3 — Multi-paradigm: Shred & Reassemble · due 2026-09-06
Turn on hybrid records across engines.
- [ ] Heuristic classifier v1 (relational / document / vector / time-series)
- [ ] Shredder: split hybrid payloads by paradigm
- [ ] Catalog: GUID → fragment-location registry (durable)
- [ ] Second adapter: MongoDB (document)
- [ ] Reassembly with partial-failure (degraded) policy
- **Done when:** a profile with bio + embedding splits across two engines and rejoins.

## M4 — Search & Vector · due 2026-10-06
- [ ] `search` intent end-to-end
- [ ] Vector adapter (Milvus or Pinecone)
- [ ] Time-series adapter (InfluxDB)
- [ ] Streaming search results

## M5 — Hardening · due 2026-11-06
- [ ] Observability: tracing across shards, routing-decision logs
- [ ] AuthN/Z on the upstream API
- [ ] Plugin sandboxing + supervision (restart, health, timeouts)
- [ ] Benchmarks + load tests
- [ ] Second client SDK (JS/TS)

## M6 — Public Launch · due 2026-12-06
- [ ] Docs site + quickstart
- [ ] Plugin registry / discovery
- [ ] Example apps
- [ ] v1.0 tag + announcement

---

### Tracking
Milestones and issues live on GitHub so you can watch the checkboxes fill in. Update this file
whenever scope changes — it is the human-readable mirror of the milestone board.
