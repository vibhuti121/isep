// Command isep-adapter-postgres is the reference downstream adapter: an
// out-of-process plugin that implements isep.v1.Adapter over PostgreSQL.
//
// It binds an ephemeral port, prints the handshake line on stdout (so the core
// can find it), then serves. Payloads are stored as JSONB keyed by the
// core-minted GUID. The Decision-1 `exact` fidelity list is persisted verbatim
// alongside the data so big ints / decimals / etc. round-trip losslessly.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/structpb"

	plugin "github.com/vibhuti121/isep/internal/plugin"
	isepv1 "github.com/vibhuti121/isep/spec/gen/isepv1"
)

const createTableSQL = `
CREATE TABLE IF NOT EXISTS isep_records (
	guid       TEXT PRIMARY KEY,
	collection TEXT NOT NULL,
	data       JSONB NOT NULL,
	exact      JSONB NOT NULL DEFAULT '[]'
)`

func main() {
	lis, err := net.Listen("tcp", "127.0.0.1:0") // ephemeral port
	if err != nil {
		log.Fatalf("adapter: listen: %v", err)
	}
	grpcServer := grpc.NewServer()
	isepv1.RegisterAdapterServer(grpcServer, &adapter{})

	// Announce ourselves to the core, then serve.
	fmt.Println(plugin.HandshakeLine("tcp", lis.Addr().String()))
	if err := grpcServer.Serve(lis); err != nil {
		log.Fatalf("adapter: serve: %v", err)
	}
}

type adapter struct {
	isepv1.UnimplementedAdapterServer
	pool *pgxpool.Pool
}

func (a *adapter) Connect(ctx context.Context, req *isepv1.ConnectRequest) (*isepv1.ConnectResponse, error) {
	dsn := req.GetConfig()["dsn"]
	if dsn == "" {
		dsn = os.Getenv("ISEP_PG_DSN")
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "open pool: %v", err)
	}
	if _, err := pool.Exec(ctx, createTableSQL); err != nil {
		pool.Close()
		return nil, status.Errorf(codes.Unavailable, "create table: %v", err)
	}
	a.pool = pool
	log.Printf("adapter: connected to postgres, table ready")
	return &isepv1.ConnectResponse{
		Status:       ok(),
		AdapterId:    "postgres",
		Capabilities: caps(),
	}, nil
}

func (a *adapter) Health(ctx context.Context, _ *isepv1.HealthRequest) (*isepv1.HealthResponse, error) {
	if a.pool == nil {
		return &isepv1.HealthResponse{Healthy: false, Detail: "not connected"}, nil
	}
	if err := a.pool.Ping(ctx); err != nil {
		return &isepv1.HealthResponse{Healthy: false, Detail: err.Error()}, nil
	}
	return &isepv1.HealthResponse{Healthy: true, Detail: "ok"}, nil
}

func (a *adapter) Capabilities(context.Context, *isepv1.CapabilitiesRequest) (*isepv1.CapabilitiesResponse, error) {
	return &isepv1.CapabilitiesResponse{Capabilities: caps()}, nil
}

func (a *adapter) Store(ctx context.Context, req *isepv1.AdapterStoreRequest) (*isepv1.AdapterStoreResponse, error) {
	if a.pool == nil {
		return nil, status.Error(codes.FailedPrecondition, "adapter not connected")
	}
	dataJSON, err := protojson.Marshal(req.GetData())
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "marshal data: %v", err)
	}
	exactJSON, err := json.Marshal(toStored(req.GetExact()))
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "marshal exact: %v", err)
	}
	const q = `INSERT INTO isep_records (guid, collection, data, exact)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (guid) DO UPDATE
		SET collection = EXCLUDED.collection, data = EXCLUDED.data, exact = EXCLUDED.exact`
	if _, err := a.pool.Exec(ctx, q, req.GetGuid(), req.GetCollection(), string(dataJSON), string(exactJSON)); err != nil {
		return nil, status.Errorf(codes.Internal, "insert: %v", err)
	}
	return &isepv1.AdapterStoreResponse{Status: ok()}, nil
}

func (a *adapter) Fetch(ctx context.Context, req *isepv1.AdapterFetchRequest) (*isepv1.AdapterFetchResponse, error) {
	if a.pool == nil {
		return nil, status.Error(codes.FailedPrecondition, "adapter not connected")
	}
	guid := req.GetGuid()
	if guid == "" {
		return nil, status.Error(codes.Unimplemented, "skeleton supports fetch-by-guid only")
	}
	const q = `SELECT guid, collection, data, exact FROM isep_records WHERE guid = $1`
	var g, coll string
	var dataB, exactB []byte
	if err := a.pool.QueryRow(ctx, q, guid).Scan(&g, &coll, &dataB, &exactB); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return &isepv1.AdapterFetchResponse{Status: &isepv1.Status{Code: isepv1.Status_NOT_FOUND}}, nil
		}
		return nil, status.Errorf(codes.Internal, "query: %v", err)
	}
	data := &structpb.Struct{}
	if err := protojson.Unmarshal(dataB, data); err != nil {
		return nil, status.Errorf(codes.Internal, "unmarshal data: %v", err)
	}
	rec := &isepv1.Record{
		Guid:       g,
		Collection: coll,
		Data:       data,
		Exact:      fromStored(exactB),
	}
	return &isepv1.AdapterFetchResponse{Records: []*isepv1.Record{rec}, Status: ok()}, nil
}

// storedExact is the on-disk JSON shape for a TypedField. Type is stored as its
// enum number so new ExactType values persist without a migration.
type storedExact struct {
	Path      string `json:"path"`
	Type      int32  `json:"type"`
	Canonical string `json:"canonical"`
}

func toStored(fs []*isepv1.TypedField) []storedExact {
	out := make([]storedExact, 0, len(fs))
	for _, f := range fs {
		out = append(out, storedExact{Path: f.GetPath(), Type: int32(f.GetType()), Canonical: f.GetCanonical()})
	}
	return out
}

func fromStored(b []byte) []*isepv1.TypedField {
	var rows []storedExact
	if len(b) == 0 || json.Unmarshal(b, &rows) != nil {
		return nil
	}
	out := make([]*isepv1.TypedField, 0, len(rows))
	for _, r := range rows {
		out = append(out, &isepv1.TypedField{
			Path:      r.Path,
			Type:      isepv1.ExactType(r.Type),
			Canonical: r.Canonical,
		})
	}
	return out
}

func caps() *isepv1.Capabilities {
	return &isepv1.Capabilities{
		SupportsSearch:       false,
		SupportsVector:       false,
		SupportsTransactions: true,
		SupportedOps:         []isepv1.Comparison_Op{isepv1.Comparison_EQ},
		SupportedLogic:       []isepv1.BoolGroup_Logic{isepv1.BoolGroup_AND},
		SupportedExactTypes: []isepv1.ExactType{
			isepv1.ExactType_INT64, isepv1.ExactType_UINT64, isepv1.ExactType_BIGINT,
			isepv1.ExactType_DECIMAL, isepv1.ExactType_FLOAT_SPECIAL, isepv1.ExactType_BYTES,
			isepv1.ExactType_TIMESTAMP, isepv1.ExactType_DATE, isepv1.ExactType_DURATION,
			isepv1.ExactType_UUID,
		},
	}
}

func ok() *isepv1.Status { return &isepv1.Status{Code: isepv1.Status_OK} }
