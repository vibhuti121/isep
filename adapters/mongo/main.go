// Command isep-adapter-mongo is the document downstream adapter: an
// out-of-process plugin that implements isep.v1.Adapter over MongoDB. It mirrors
// the Postgres adapter's handshake + lifecycle so the core treats both engines
// identically.
//
// Unlike an opaque-blob store, this writes each record as a NATIVE BSON document
//
//	{ _id: <guid>, collection: <name>, data: <native BSON>, exact: [ ... ] }
//
// so the `data` subdocument is queryable with Mongo's own operators — the whole
// point of having a document engine. structpb.Struct is converted to/from BSON
// via canonical JSON (protojson → json → map) so fidelity exactly matches the
// Postgres adapter and the `exact` sidecar still round-trips losslessly.
//
// Search and Delete are intentionally Unimplemented in this slice.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"strings"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/structpb"

	plugin "github.com/vibhuti121/isep/internal/plugin"
	isepv1 "github.com/vibhuti121/isep/spec/gen/isepv1"
)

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
	client *mongo.Client
	db     *mongo.Database
}

func (a *adapter) Connect(ctx context.Context, req *isepv1.ConnectRequest) (*isepv1.ConnectResponse, error) {
	uri := req.GetConfig()["uri"]
	if uri == "" {
		uri = os.Getenv("ISEP_MONGO_URI")
	}
	if uri == "" {
		return nil, status.Error(codes.InvalidArgument, "no mongo uri (config[\"uri\"] or ISEP_MONGO_URI)")
	}
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "connect: %v", err)
	}
	if err := client.Ping(ctx, nil); err != nil {
		_ = client.Disconnect(ctx)
		return nil, status.Errorf(codes.Unavailable, "ping: %v", err)
	}
	dbName := req.GetConfig()["db"]
	if dbName == "" {
		dbName = dbNameFromURI(uri)
	}
	a.client = client
	a.db = client.Database(dbName)
	log.Printf("adapter: connected to mongo, db=%q", dbName)
	return &isepv1.ConnectResponse{
		Status:       ok(),
		AdapterId:    "mongo",
		Capabilities: caps(),
	}, nil
}

func (a *adapter) Health(ctx context.Context, _ *isepv1.HealthRequest) (*isepv1.HealthResponse, error) {
	if a.client == nil {
		return &isepv1.HealthResponse{Healthy: false, Detail: "not connected"}, nil
	}
	if err := a.client.Ping(ctx, nil); err != nil {
		return &isepv1.HealthResponse{Healthy: false, Detail: err.Error()}, nil
	}
	return &isepv1.HealthResponse{Healthy: true, Detail: "ok"}, nil
}

func (a *adapter) Capabilities(context.Context, *isepv1.CapabilitiesRequest) (*isepv1.CapabilitiesResponse, error) {
	return &isepv1.CapabilitiesResponse{Capabilities: caps()}, nil
}

func (a *adapter) Store(ctx context.Context, req *isepv1.AdapterStoreRequest) (*isepv1.AdapterStoreResponse, error) {
	if a.db == nil {
		return nil, status.Error(codes.FailedPrecondition, "adapter not connected")
	}
	// structpb.Struct → canonical JSON → map, so it persists as native BSON
	// (a queryable subdocument), not an opaque string. Same canonicalization as
	// the Postgres adapter, so numbers/nesting round-trip identically.
	dataJSON, err := protojson.Marshal(req.GetData())
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "marshal data: %v", err)
	}
	var dataMap bson.M
	if err := json.Unmarshal(dataJSON, &dataMap); err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "to bson: %v", err)
	}
	doc := bson.M{
		"_id":        req.GetGuid(),
		"collection": req.GetCollection(),
		"data":       dataMap,
		"exact":      toStored(req.GetExact()),
	}
	coll := a.db.Collection(req.GetCollection())
	if _, err := coll.ReplaceOne(ctx, bson.M{"_id": req.GetGuid()}, doc, options.Replace().SetUpsert(true)); err != nil {
		return nil, status.Errorf(codes.Internal, "upsert: %v", err)
	}
	return &isepv1.AdapterStoreResponse{Status: ok()}, nil
}

func (a *adapter) Fetch(ctx context.Context, req *isepv1.AdapterFetchRequest) (*isepv1.AdapterFetchResponse, error) {
	if a.db == nil {
		return nil, status.Error(codes.FailedPrecondition, "adapter not connected")
	}
	guid := req.GetGuid()
	if guid == "" {
		return nil, status.Error(codes.Unimplemented, "fetch-by-guid only for now")
	}
	var raw storedDoc
	err := a.db.Collection(req.GetCollection()).FindOne(ctx, bson.M{"_id": guid}).Decode(&raw)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return &isepv1.AdapterFetchResponse{Status: &isepv1.Status{Code: isepv1.Status_NOT_FOUND}}, nil
		}
		return nil, status.Errorf(codes.Internal, "find: %v", err)
	}
	// Native BSON → canonical JSON → structpb.Struct (reverse of Store).
	dataJSON, err := json.Marshal(raw.Data)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "from bson: %v", err)
	}
	data := &structpb.Struct{}
	if err := protojson.Unmarshal(dataJSON, data); err != nil {
		return nil, status.Errorf(codes.Internal, "unmarshal data: %v", err)
	}
	rec := &isepv1.Record{
		Guid:       raw.ID,
		Collection: raw.Collection,
		Data:       data,
		Exact:      fromStored(raw.Exact),
	}
	return &isepv1.AdapterFetchResponse{Records: []*isepv1.Record{rec}, Status: ok()}, nil
}

// storedDoc is the BSON shape of a stored record. data is a free-form
// subdocument; exact is the fidelity sidecar.
type storedDoc struct {
	ID         string        `bson:"_id"`
	Collection string        `bson:"collection"`
	Data       bson.M        `bson:"data"`
	Exact      []storedExact `bson:"exact"`
}

// storedExact mirrors the Postgres adapter's on-disk shape for a TypedField.
// Type is the enum number so new ExactType values persist without a migration.
type storedExact struct {
	Path      string `bson:"path"`
	Type      int32  `bson:"type"`
	Canonical string `bson:"canonical"`
}

func toStored(fs []*isepv1.TypedField) []storedExact {
	out := make([]storedExact, 0, len(fs))
	for _, f := range fs {
		out = append(out, storedExact{Path: f.GetPath(), Type: int32(f.GetType()), Canonical: f.GetCanonical()})
	}
	return out
}

func fromStored(rows []storedExact) []*isepv1.TypedField {
	if len(rows) == 0 {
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

// dbNameFromURI extracts the default database from a mongodb URI's path
// (mongodb://host:port/<db>?opts), defaulting to "isep".
func dbNameFromURI(uri string) string {
	rest := uri
	if i := strings.Index(rest, "://"); i >= 0 {
		rest = rest[i+3:]
	}
	if i := strings.Index(rest, "/"); i >= 0 {
		rest = rest[i+1:]
	} else {
		return "isep"
	}
	if i := strings.IndexAny(rest, "?"); i >= 0 {
		rest = rest[:i]
	}
	if rest == "" {
		return "isep"
	}
	return rest
}

func caps() *isepv1.Capabilities {
	return &isepv1.Capabilities{
		SupportsSearch: false,
		SupportsVector: false,
		// A standalone mongod (our dev compose) has no multi-doc transactions;
		// they require a replica set. Advertise honestly.
		SupportsTransactions: false,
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
