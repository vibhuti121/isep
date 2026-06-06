// Command core is the ISEP engine.
//
// It serves the upstream isep.v1.Isep service (clients connect here), launches
// BOTH downstream adapters (Postgres + MongoDB) as out-of-process plugins, and
// routes every payload to the right one. As of M2 routing is REAL: a structural
// classifier picks the paradigm and a routing registry pins each collection to
// one engine for life.
//
// Flow:
//
//	                              ┌─(spawn+gRPC)─> postgres adapter ─> Postgres
//	client ─gRPC─> core ─route─> ┤
//	                              └─(spawn+gRPC)─> mongo adapter    ─> MongoDB
//
// Routing decision (see classifyRouter.RouteStore):
//  1. If the collection is already in the registry, use that engine (a
//     collection lives in exactly ONE engine — first write decides).
//  2. Else if the client set RequestHeader.attributes["paradigm"], honor it.
//  3. Else classify the payload's structure (internal/classify).
//
// Store mints the GUID here (per ADR 0001, the core owns GUID generation).
package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/vibhuti121/isep/internal/classify"
	plugin "github.com/vibhuti121/isep/internal/plugin"
	isepv1 "github.com/vibhuti121/isep/spec/gen/isepv1"
)

const defaultCoreAddr = ":50051"

func main() {
	coreAddr := envOr("ISEP_CORE_ADDR", defaultCoreAddr)
	pgAdapterBin := envOr("ISEP_PG_ADAPTER", "bin/isep-adapter-postgres")
	mongoAdapterBin := envOr("ISEP_MONGO_ADAPTER", "bin/isep-adapter-mongo")
	dsn := envOr("ISEP_PG_DSN", "postgres://isep:isep@localhost:5432/isep?sslmode=disable")
	mongoURI := envOr("ISEP_MONGO_URI", "mongodb://localhost:27017/isep")

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// --- Launch the Postgres adapter (relational engine). ---
	pg, closePG, err := launchAdapter(pgAdapterBin)
	if err != nil {
		log.Fatalf("core: launch postgres adapter: %v", err)
	}
	defer closePG()

	// --- Launch the Mongo adapter (document engine). ---
	mongo, closeMongo, err := launchAdapter(mongoAdapterBin)
	if err != nil {
		log.Fatalf("core: launch mongo adapter: %v", err)
	}
	defer closeMongo()

	connectCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if _, err := pg.Connect(connectCtx, &isepv1.ConnectRequest{Config: map[string]string{"dsn": dsn}}); err != nil {
		log.Fatalf("core: postgres Connect failed: %v", err)
	}
	log.Printf("core: postgres adapter connected (relational)")
	if _, err := mongo.Connect(connectCtx, &isepv1.ConnectRequest{Config: map[string]string{"uri": mongoURI}}); err != nil {
		log.Fatalf("core: mongo Connect failed: %v", err)
	}
	log.Printf("core: mongo adapter connected (document)")

	// --- The routing registry. The core owns its own small pg pool for it. ---
	routing, err := newPGRoutingStore(ctx, dsn)
	if err != nil {
		log.Fatalf("core: open routing store: %v", err)
	}
	defer routing.close()

	router := &classifyRouter{
		store: routing,
		adapters: map[string]isepv1.AdapterClient{
			string(classify.Relational): pg,
			string(classify.Document):   mongo,
		},
	}

	// --- Serve the upstream Isep service. ---
	lis, err := net.Listen("tcp", coreAddr)
	if err != nil {
		log.Fatalf("core: listen %s: %v", coreAddr, err)
	}
	grpcServer := grpc.NewServer()
	isepv1.RegisterIsepServer(grpcServer, &server{router: router})

	go func() {
		<-ctx.Done()
		log.Printf("core: shutting down")
		grpcServer.GracefulStop()
	}()

	log.Printf("core: serving isep.v1.Isep on %s", coreAddr)
	if err := grpcServer.Serve(lis); err != nil {
		log.Fatalf("core: serve: %v", err)
	}
}

// Router selects the engine + adapter for a request.
//
// SEAM (M4): vector / time-series paradigms add new engines + map entries; the
// classifier (internal/classify) gains the rules. SEAM (M3): a hybrid payload
// would be shredded across adapters here (each fragment bound by one GUID); for
// now a whole collection maps to exactly one engine.
type Router interface {
	// RouteStore decides the engine for a write, persisting the decision.
	RouteStore(ctx context.Context, collection, paradigmHint string, data *structpb.Struct) (engine string, adapter isepv1.AdapterClient, err error)
	// RouteFetch resolves the engine for a read from the registry.
	RouteFetch(ctx context.Context, collection string) (engine string, adapter isepv1.AdapterClient, err error)
}

// classifyRouter is the real router: registry + structural classifier.
type classifyRouter struct {
	store    RoutingStore
	adapters map[string]isepv1.AdapterClient
}

func (r *classifyRouter) RouteStore(ctx context.Context, collection, hint string, data *structpb.Struct) (string, isepv1.AdapterClient, error) {
	// 1. A collection lives in exactly one engine — if already bound, reuse it.
	if engine, ok, err := r.store.Get(ctx, collection); err != nil {
		return "", nil, status.Errorf(codes.Unavailable, "routing lookup: %v", err)
	} else if ok {
		ad, err := r.adapterFor(engine)
		return engine, ad, err
	}

	// 2. First time we've seen this collection. Client override beats classifier.
	var decided string
	switch {
	case classify.Valid(hint):
		decided = hint
	default:
		decided = string(classify.Classify(data))
	}

	// 3. Persist first-write-wins (race-safe), then use the EFFECTIVE engine.
	effective, err := r.store.Put(ctx, collection, decided)
	if err != nil {
		return "", nil, status.Errorf(codes.Unavailable, "routing persist: %v", err)
	}
	ad, err := r.adapterFor(effective)
	return effective, ad, err
}

func (r *classifyRouter) RouteFetch(ctx context.Context, collection string) (string, isepv1.AdapterClient, error) {
	engine, ok, err := r.store.Get(ctx, collection)
	if err != nil {
		return "", nil, status.Errorf(codes.Unavailable, "routing lookup: %v", err)
	}
	if !ok {
		// Fetch before any write to this collection: we have no engine to ask.
		return "", nil, status.Errorf(codes.NotFound, "collection %q has never been written, so it has no routing", collection)
	}
	ad, err := r.adapterFor(engine)
	return engine, ad, err
}

func (r *classifyRouter) adapterFor(engine string) (isepv1.AdapterClient, error) {
	ad, ok := r.adapters[engine]
	if !ok {
		return nil, status.Errorf(codes.Internal, "no adapter registered for engine %q", engine)
	}
	return ad, nil
}

// server implements isep.v1.Isep. Unimplemented methods (Search, Delete) fall
// through to UnimplementedIsepServer and return codes.Unimplemented.
type server struct {
	isepv1.UnimplementedIsepServer
	router Router
}

func (s *server) Store(ctx context.Context, req *isepv1.StoreRequest) (*isepv1.StoreResponse, error) {
	guid := "isep-" + uuid.NewString()

	// The paradigm override (if any) rides in the existing header attributes map.
	hint := req.GetHeader().GetAttributes()["paradigm"]
	engine, adapter, err := s.router.RouteStore(ctx, req.GetCollection(), hint, req.GetData())
	if err != nil {
		return nil, err // already a status error
	}
	log.Printf("core: store collection=%q → %s engine (guid=%s)", req.GetCollection(), engine, guid)

	// SEAM (M3): a hybrid payload would be shredded across adapters here, each
	// fragment bound by this same guid. For now it lands whole in one engine.
	if _, err := adapter.Store(ctx, &isepv1.AdapterStoreRequest{
		Guid:       guid,
		Collection: req.GetCollection(),
		Data:       req.GetData(),
		Exact:      req.GetExact(),
	}); err != nil {
		return nil, status.Errorf(codes.Internal, "adapter store: %v", err)
	}
	return &isepv1.StoreResponse{Guid: guid, Status: ok()}, nil
}

func (s *server) Fetch(ctx context.Context, req *isepv1.FetchRequest) (*isepv1.FetchResponse, error) {
	guid := req.GetGuid()
	if guid == "" {
		// Predicate fetch (EQ+AND) is reserved for a later slice increment.
		return nil, status.Error(codes.Unimplemented, "fetch-by-guid only for now")
	}
	engine, adapter, err := s.router.RouteFetch(ctx, req.GetCollection())
	if err != nil {
		return nil, err // already a status error (incl. NotFound)
	}
	log.Printf("core: fetch collection=%q → %s engine (guid=%s)", req.GetCollection(), engine, guid)

	// SEAM (M3): scatter-gather across adapters + reassembly lands here. For now
	// the single fragment is fetched from the one owning engine.
	resp, err := adapter.Fetch(ctx, &isepv1.AdapterFetchRequest{
		Collection: req.GetCollection(),
		Selector:   &isepv1.AdapterFetchRequest_Guid{Guid: guid},
	})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "adapter fetch: %v", err)
	}
	return &isepv1.FetchResponse{Records: resp.GetRecords(), Status: ok()}, nil
}

// launchAdapter spawns the adapter binary, reads its stdout handshake line, and
// dials it. The returned cleanup kills the subprocess.
func launchAdapter(binPath string) (isepv1.AdapterClient, func(), error) {
	cmd := exec.Command(binPath)
	cmd.Stderr = os.Stderr // surface adapter logs alongside core logs
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, fmt.Errorf("stdout pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, fmt.Errorf("start %s (did you run `make build`?): %w", binPath, err)
	}

	reader := bufio.NewReader(stdout)
	var addr string
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			_ = cmd.Process.Kill()
			return nil, nil, fmt.Errorf("adapter exited before handshake: %w", err)
		}
		if _, a, ok := plugin.ParseHandshake(line); ok {
			addr = a
			break
		}
		fmt.Fprint(os.Stderr, "adapter: "+line) // pass through pre-handshake noise
	}
	go io.Copy(os.Stderr, reader) // drain remaining adapter stdout

	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		_ = cmd.Process.Kill()
		return nil, nil, fmt.Errorf("dial adapter at %s: %w", addr, err)
	}
	log.Printf("core: adapter handshake ok, dialing %s", addr)

	cleanup := func() {
		_ = conn.Close()
		_ = cmd.Process.Kill()
	}
	return isepv1.NewAdapterClient(conn), cleanup, nil
}

func ok() *isepv1.Status { return &isepv1.Status{Code: isepv1.Status_OK} }

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}
