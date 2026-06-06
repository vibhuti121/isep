package main

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// RoutingStore persists the collection→engine binding. Routing is decided ONCE,
// the first time a collection is written ("first write decides"), and both Store
// and Fetch consult the store so they can never disagree about where a
// collection's data lives.
//
// It is an interface (not a concrete type) on purpose: today it is Postgres-
// backed because the core already knows ISEP_PG_DSN, but routing metadata is
// conceptually a METASTORE concern, not a relational-engine concern. Keeping it
// swappable lets a future build move it to a dedicated metastore (etcd, a
// separate schema, etc.) without touching the router.
//
// SEAM (M3): this table is the seed of the shred map. M3 generalizes
// collection→engine into guid→[]fragment(engine, path-subset) so a single
// record can be split across engines and reassembled on fetch.
type RoutingStore interface {
	// Get returns the engine bound to collection, or ok=false if unseen.
	Get(ctx context.Context, collection string) (engine string, ok bool, err error)
	// Put binds collection→engine if unbound and returns the EFFECTIVE engine
	// (the already-stored one wins on a race — first write decides).
	Put(ctx context.Context, collection, engine string) (effective string, err error)
}

type pgRoutingStore struct{ pool *pgxpool.Pool }

const createRoutingTableSQL = `
CREATE TABLE IF NOT EXISTS isep_routing (
	collection TEXT PRIMARY KEY,
	engine     TEXT NOT NULL
)`

// newPGRoutingStore opens a small pool the core owns and ensures the table.
func newPGRoutingStore(ctx context.Context, dsn string) (*pgRoutingStore, error) {
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, err
	}
	if _, err := pool.Exec(ctx, createRoutingTableSQL); err != nil {
		pool.Close()
		return nil, err
	}
	return &pgRoutingStore{pool: pool}, nil
}

func (s *pgRoutingStore) close() {
	if s.pool != nil {
		s.pool.Close()
	}
}

func (s *pgRoutingStore) Get(ctx context.Context, collection string) (string, bool, error) {
	const q = `SELECT engine FROM isep_routing WHERE collection = $1`
	var engine string
	if err := s.pool.QueryRow(ctx, q, collection).Scan(&engine); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", false, nil
		}
		return "", false, err
	}
	return engine, true, nil
}

func (s *pgRoutingStore) Put(ctx context.Context, collection, engine string) (string, error) {
	// DO NOTHING on conflict makes this first-write-wins and race-safe: a second
	// concurrent writer's engine is ignored, then we read back the winner.
	const ins = `INSERT INTO isep_routing (collection, engine)
		VALUES ($1, $2)
		ON CONFLICT (collection) DO NOTHING`
	if _, err := s.pool.Exec(ctx, ins, collection, engine); err != nil {
		return "", err
	}
	effective, _, err := s.Get(ctx, collection)
	if err != nil {
		return "", err
	}
	return effective, nil
}
