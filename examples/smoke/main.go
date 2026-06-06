// Command smoke is the end-to-end test. It talks to the core over the public
// isep.v1.Isep gRPC API (NO SQL, NO DB name — exactly what a client sees) and
// proves that REAL routing works: a flat record lands in Postgres, a nested
// record lands in MongoDB, both round-trip through the core, and a direct probe
// of each database confirms each record is in its engine and NOT the other.
//
//	smoke ─Store(flat)───> core ─classify→relational─> Postgres
//	smoke ─Store(nested)─> core ─classify→document───> MongoDB
//	smoke ─Fetch(both)───> core ─registry────────────> right engine ─> back
//	smoke ─(direct)──────> Postgres + MongoDB ─> assert cross-routing
//
// Prints PASS / FAIL per assertion and exits non-zero on any FAIL.
package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/types/known/structpb"

	isepv1 "github.com/vibhuti121/isep/spec/gen/isepv1"
)

const bigBalance = "9007199254740993" // 2^53 + 1 — unrepresentable as float64

func main() {
	if err := run(); err != nil {
		fmt.Printf("FAIL: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("\nPASS: routing proven — flat→Postgres, nested→MongoDB, both round-trip, cross-routing confirmed")
}

func run() error {
	coreAddr := envOr("ISEP_CORE_ADDR", "localhost:50051")
	pgDSN := envOr("ISEP_PG_DSN", "postgres://isep:isep@localhost:5432/isep?sslmode=disable")
	mongoURI := envOr("ISEP_MONGO_URI", "mongodb://localhost:27017/isep")

	conn, err := grpc.NewClient(coreAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return fmt.Errorf("dial core at %s: %w", coreAddr, err)
	}
	defer conn.Close()
	client := isepv1.NewIsepClient(conn)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// === 1. Store a FLAT record → should classify relational → Postgres. ===
	flat, err := structpb.NewStruct(map[string]any{
		"name":  "Ada Lovelace",
		"email": "ada@analytical.engine",
		"plan":  "founder",
	})
	if err != nil {
		return fmt.Errorf("build flat struct: %w", err)
	}
	usersGUID, err := store(ctx, client, "users", flat, []*isepv1.TypedField{{
		Path:      "account_balance",
		Type:      isepv1.ExactType_INT64,
		Canonical: bigBalance,
	}})
	if err != nil {
		return fmt.Errorf("store flat: %w", err)
	}
	fmt.Printf("stored flat   → collection=users    guid=%s\n", usersGUID)

	// === 2. Store a NESTED record → should classify document → MongoDB. ===
	nested, err := structpb.NewStruct(map[string]any{
		"username": "ada",
		"address":  map[string]any{"city": "London", "zip": "NW1"},
		"roles":    []any{"admin", "beta"},
	})
	if err != nil {
		return fmt.Errorf("build nested struct: %w", err)
	}
	profilesGUID, err := store(ctx, client, "profiles", nested, nil)
	if err != nil {
		return fmt.Errorf("store nested: %w", err)
	}
	fmt.Printf("stored nested → collection=profiles guid=%s\n", profilesGUID)

	// === 3. Fetch BOTH back through the core and assert round-trip. ===
	gotFlat, err := fetchOne(ctx, client, "users", usersGUID)
	if err != nil {
		return fmt.Errorf("fetch flat: %w", err)
	}
	if name := gotFlat.GetData().GetFields()["name"].GetStringValue(); name != "Ada Lovelace" {
		return fmt.Errorf("flat name mismatch: got %q", name)
	}
	bal := findExact(gotFlat.GetExact(), "account_balance")
	if bal == nil || bal.GetCanonical() != bigBalance || bal.GetType() != isepv1.ExactType_INT64 {
		return fmt.Errorf("flat exact INT64 lost fidelity: %+v", bal)
	}
	fmt.Printf("round-trip flat   ✓ name=%q account_balance(exact INT64)=%s\n", "Ada Lovelace", bal.GetCanonical())

	gotNested, err := fetchOne(ctx, client, "profiles", profilesGUID)
	if err != nil {
		return fmt.Errorf("fetch nested: %w", err)
	}
	city := gotNested.GetData().GetFields()["address"].GetStructValue().GetFields()["city"].GetStringValue()
	if city != "London" {
		return fmt.Errorf("nested address.city mismatch: got %q", city)
	}
	roles := gotNested.GetData().GetFields()["roles"].GetListValue().GetValues()
	if len(roles) != 2 {
		return fmt.Errorf("nested roles length: got %d, want 2", len(roles))
	}
	fmt.Printf("round-trip nested ✓ address.city=%q roles=%d\n", city, len(roles))

	// === 4. DIRECT-DB PROOF: each record lives in its engine, NOT the other. ===
	inPG, err := pgHasGUID(ctx, pgDSN, usersGUID)
	if err != nil {
		return fmt.Errorf("probe postgres for flat: %w", err)
	}
	if !inPG {
		return fmt.Errorf("expected flat record %s in Postgres, not found", usersGUID)
	}
	notInPG, err := pgHasGUID(ctx, pgDSN, profilesGUID)
	if err != nil {
		return fmt.Errorf("probe postgres for nested: %w", err)
	}
	if notInPG {
		return fmt.Errorf("nested record %s should NOT be in Postgres", profilesGUID)
	}
	fmt.Printf("direct Postgres   ✓ has flat(%s), does NOT have nested\n", short(usersGUID))

	inMongo, err := mongoHasGUID(ctx, mongoURI, "profiles", profilesGUID)
	if err != nil {
		return fmt.Errorf("probe mongo for nested: %w", err)
	}
	if !inMongo {
		return fmt.Errorf("expected nested record %s in MongoDB, not found", profilesGUID)
	}
	notInMongo, err := mongoHasGUID(ctx, mongoURI, "users", usersGUID)
	if err != nil {
		return fmt.Errorf("probe mongo for flat: %w", err)
	}
	if notInMongo {
		return fmt.Errorf("flat record %s should NOT be in MongoDB", usersGUID)
	}
	fmt.Printf("direct MongoDB    ✓ has nested(%s), does NOT have flat\n", short(profilesGUID))

	return nil
}

func store(ctx context.Context, c isepv1.IsepClient, collection string, data *structpb.Struct, exact []*isepv1.TypedField) (string, error) {
	resp, err := c.Store(ctx, &isepv1.StoreRequest{
		Header:     &isepv1.RequestHeader{RequestId: "smoke-store", Tenant: "demo"},
		Collection: collection,
		Data:       data,
		Exact:      exact,
	})
	if err != nil {
		return "", err
	}
	if resp.GetGuid() == "" {
		return "", fmt.Errorf("empty GUID (status %v)", resp.GetStatus())
	}
	return resp.GetGuid(), nil
}

func fetchOne(ctx context.Context, c isepv1.IsepClient, collection, guid string) (*isepv1.Record, error) {
	resp, err := c.Fetch(ctx, &isepv1.FetchRequest{
		Header:     &isepv1.RequestHeader{RequestId: "smoke-fetch", Tenant: "demo"},
		Collection: collection,
		Selector:   &isepv1.FetchRequest_Guid{Guid: guid},
	})
	if err != nil {
		return nil, err
	}
	recs := resp.GetRecords()
	if len(recs) != 1 {
		return nil, fmt.Errorf("expected 1 record, got %d", len(recs))
	}
	if recs[0].GetGuid() != guid {
		return nil, fmt.Errorf("guid mismatch: want %s got %s", guid, recs[0].GetGuid())
	}
	return recs[0], nil
}

func pgHasGUID(ctx context.Context, dsn, guid string) (bool, error) {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return false, err
	}
	defer conn.Close(ctx)
	var n int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM isep_records WHERE guid = $1`, guid).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

func mongoHasGUID(ctx context.Context, uri, collection, guid string) (bool, error) {
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	if err != nil {
		return false, err
	}
	defer client.Disconnect(ctx)
	db := client.Database("isep")
	n, err := db.Collection(collection).CountDocuments(ctx, bson.M{"_id": guid})
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func findExact(fs []*isepv1.TypedField, path string) *isepv1.TypedField {
	for _, f := range fs {
		if f.GetPath() == path {
			return f
		}
	}
	return nil
}

func short(guid string) string {
	if len(guid) > 13 {
		return guid[:13] + "…"
	}
	return guid
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
