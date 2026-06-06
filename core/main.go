// Command core is the ISEP engine (walking-skeleton stage).
//
// It serves the upstream isep.v1.Isep service (clients connect here), launches
// the Postgres adapter as an OUT-OF-PROCESS plugin, and routes every payload to
// it. There is no real classification yet — the Router seam below is where the
// 4-paradigm brain plugs in later.
//
// Flow proven by this skeleton:
//
//	client --gRPC--> core --(spawn + gRPC)--> postgres adapter --> Postgres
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

	plugin "github.com/vibhuti121/isep/internal/plugin"
	isepv1 "github.com/vibhuti121/isep/spec/gen/isepv1"
)

const defaultCoreAddr = ":50051"

func main() {
	coreAddr := envOr("ISEP_CORE_ADDR", defaultCoreAddr)
	adapterBin := envOr("ISEP_PG_ADAPTER", "bin/isep-adapter-postgres")
	dsn := envOr("ISEP_PG_DSN", "postgres://isep:isep@localhost:5432/isep?sslmode=disable")

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// --- Launch the Postgres adapter out-of-process and connect it. ---
	adapter, closeAdapter, err := launchAdapter(adapterBin)
	if err != nil {
		log.Fatalf("core: launch adapter: %v", err)
	}
	defer closeAdapter()

	connectCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if _, err := adapter.Connect(connectCtx, &isepv1.ConnectRequest{
		Config: map[string]string{"dsn": dsn},
	}); err != nil {
		log.Fatalf("core: adapter Connect failed: %v", err)
	}
	log.Printf("core: postgres adapter connected")

	// --- Serve the upstream Isep service. ---
	lis, err := net.Listen("tcp", coreAddr)
	if err != nil {
		log.Fatalf("core: listen %s: %v", coreAddr, err)
	}
	grpcServer := grpc.NewServer()
	isepv1.RegisterIsepServer(grpcServer, &server{router: staticRouter{adapter: adapter}})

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

// Router selects the adapter for a payload.
//
// SEAM: the real heuristic router (tabular→SQL, nested→document, float-array→
// vector, time-series→TS) replaces staticRouter here. For the skeleton there is
// exactly one adapter, so Route is constant.
type Router interface {
	Route(collection string, data *structpb.Struct) isepv1.AdapterClient
}

type staticRouter struct{ adapter isepv1.AdapterClient }

func (r staticRouter) Route(string, *structpb.Struct) isepv1.AdapterClient { return r.adapter }

// server implements isep.v1.Isep. Unimplemented methods (Search, Delete) fall
// through to UnimplementedIsepServer and return codes.Unimplemented.
type server struct {
	isepv1.UnimplementedIsepServer
	router Router
}

func (s *server) Store(ctx context.Context, req *isepv1.StoreRequest) (*isepv1.StoreResponse, error) {
	guid := "isep-" + uuid.NewString()
	adapter := s.router.Route(req.GetCollection(), req.GetData())

	// SEAM: a hybrid payload would be shredded across adapters here, each
	// fragment bound by this same guid. Skeleton stores it whole in one adapter.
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
		// Predicate fetch (EQ+AND) is reserved for the next slice increment.
		return nil, status.Error(codes.Unimplemented, "skeleton supports fetch-by-guid only")
	}
	adapter := s.router.Route(req.GetCollection(), nil)

	// SEAM: scatter-gather across adapters + reassembly lands here. Skeleton
	// fetches the single fragment and returns it.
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
