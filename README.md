# ISEP — Intelligent Storage Engine Proxy

[![CI](https://github.com/vibhuti121/isep/actions/workflows/ci.yml/badge.svg)](https://github.com/vibhuti121/isep/actions/workflows/ci.yml)

> A universal database connector. Client applications send raw, unformatted data; ISEP
> autonomously deduces the structural type, routes it to the optimal underlying storage
> engine, and binds fragments of a single record across engines transparently.
>
> **The client never sends SQL. The client never names a database.**

**Status:** 🚧 Early development — building toward a public launch in ~6 months. Follow the
[roadmap](docs/ROADMAP.md) and [milestones](../../milestones).

---

## The vision

ISEP is not a database wrapper and not a SQL translator. It is a **paradigm-routing data
fabric** with a contract at its center, pluggable on *both* ends:

```
   ┌── UPSTREAM PLUGINS ──┐      ┌─── THE PIPELINE ───┐      ┌── DOWNSTREAM PLUGINS ──┐
   │  language SDKs         │      │  classify → shred   │      │  DB adapters             │
   │  (Python, JS, Java,    │ ───▶ │  → route → fan-out  │ ───▶ │  (Postgres, Mongo,       │
   │   Go, Rust clients)    │      │  → reassemble       │      │   Milvus, Influx, …)     │
   └────────────────────────┘      └─────────────────────┘      └──────────────────────────┘
        "any language in"            the open-source core           "any database out"
```

- **Upstream:** apps in *any language* talk to ISEP through a thin client SDK over one
  unified protocol (gRPC). They send generic data payloads and an intent (`store`, `fetch`,
  `search`), never database-specific commands.
- **The pipeline (core):** performs runtime structural analysis on each payload and
  categorizes it into one of four paradigms, then routes (and, for hybrid payloads, *splits*)
  the data accordingly.
- **Downstream:** each database is a small **out-of-process plugin** that wraps the engine's
  official native driver and speaks the ISEP adapter protocol. Plugins can be written in
  *any language*.

### The four paradigms (the brain)

| Incoming shape | Paradigm | Example engine |
|---|---|---|
| Tabular / flat objects | Relational SQL | PostgreSQL |
| Deeply nested / highly variable objects | Document NoSQL | MongoDB |
| High-dimensional float arrays | Vector | Milvus / Pinecone |
| Sequences with heavy time tracking | Time-Series | InfluxDB |

### Hybrid records (the mutation pipeline)

A payload mixing types — e.g. a profile with a text bio **and** a 512-dim embedding — is
*split*: flat metadata → SQL adapter, embedding → Vector adapter, bound together by a
generated **GUID**. On `fetch`, ISEP scatter-gathers the fragments and reassembles one
logical record.

---

## Architectural pillars

1. **Unified interface (upstream):** one protocol, no SQL, no dialects — intent + data only.
2. **Heuristic router (the brain):** runtime structural analysis → paradigm.
3. **Plug-and-play adapters (downstream):** out-of-process plugins over a versioned contract,
   each wrapping a native driver. Polyglot by design.
4. **Data mutation pipeline:** automatic shred + GUID binding + reassembly across engines.

## Key design decisions

- **Language (core):** Go — cheap goroutines for the scatter-gather fan-out, first-class
  gRPC, mature native DB drivers, single static binary.
- **Plugin boundary:** out-of-process gRPC (polyglot), defined behind a Go interface so the
  transport is swappable later.
- **Repo topology:** monorepo while the contract is unstable; clean seams so plugins can be
  extracted to their own repos once it stabilizes.
- **First milestone:** a vertical slice — Python SDK → core → one out-of-process Postgres
  adapter — storing and fetching one record end-to-end with zero SQL.

See [docs/design/0001-contract-design.md](docs/design/0001-contract-design.md) for the
contract reasoning.

---

## Repository layout (target)

```
isep/
├── spec/          # protobuf contracts — the constitution everyone builds against
├── core/          # Go engine: classify → route → shred → reassemble + plugin host
├── adapters/      # downstream database plugins (out-of-process)
│   └── postgres/  # first reference adapter
├── sdks/          # upstream client libraries
│   └── python/    # first client SDK
├── conformance/   # portable certification suite every adapter must pass
├── examples/      # runnable end-to-end demos
└── docs/          # design docs, ADRs, roadmap
```

## Roadmap

A six-month plan, tracked in [GitHub milestones](../../milestones). Summary in
[docs/ROADMAP.md](docs/ROADMAP.md).

## Contributing

Contribution guide coming once the contract (`spec/`) is frozen. The model: anyone can add a
**client SDK** (a new language upstream) or a **database adapter** (a new engine downstream)
by implementing the contract and passing the conformance suite.

## License

Apache License 2.0 — see [LICENSE](LICENSE).
