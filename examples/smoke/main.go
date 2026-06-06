// Command smoke is the end-to-end skeleton test: it talks to the core over the
// public isep.v1.Isep gRPC API (NO SQL, NO DB name — exactly what a client sees)
// and proves the full pipe.
//
//	smoke --Store--> core --> postgres adapter --> Postgres
//	smoke --Fetch--> core --> postgres adapter --> Postgres --> back
//
// It Stores a flat record plus one `exact` INT64 field (exercising the Decision-1
// fidelity escape hatch), then Fetches by the returned GUID and asserts the
// round-trip matches. Prints PASS / FAIL and exits non-zero on FAIL.
package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/types/known/structpb"

	isepv1 "github.com/vibhuti121/isep/spec/gen/isepv1"
)

func main() {
	if err := run(); err != nil {
		fmt.Printf("FAIL: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("PASS: store → fetch round-trip matched")
}

func run() error {
	coreAddr := envOr("ISEP_CORE_ADDR", "localhost:50051")

	conn, err := grpc.NewClient(coreAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return fmt.Errorf("dial core at %s: %w", coreAddr, err)
	}
	defer conn.Close()
	client := isepv1.NewIsepClient(conn)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// --- Build a sample payload: a flat object + one fidelity-critical field. ---
	// account_balance is a big int64 that JSON's double cannot hold exactly, so we
	// also send it in `exact` with its canonical string form.
	const bigBalance = "9007199254740993" // 2^53 + 1 — unrepresentable as float64
	data, err := structpb.NewStruct(map[string]any{
		"name":  "Ada Lovelace",
		"email": "ada@analytical.engine",
		"plan":  "founder",
	})
	if err != nil {
		return fmt.Errorf("build struct: %w", err)
	}
	exact := []*isepv1.TypedField{{
		Path:      "account_balance",
		Type:      isepv1.ExactType_INT64,
		Canonical: bigBalance,
	}}

	// --- Store ---
	storeResp, err := client.Store(ctx, &isepv1.StoreRequest{
		Header:     &isepv1.RequestHeader{RequestId: "smoke-1", Tenant: "demo"},
		Collection: "users",
		Data:       data,
		Exact:      exact,
	})
	if err != nil {
		return fmt.Errorf("Store RPC: %w", err)
	}
	guid := storeResp.GetGuid()
	if guid == "" {
		return fmt.Errorf("Store returned empty GUID (status: %v)", storeResp.GetStatus())
	}
	fmt.Printf("stored, guid = %s\n", guid)

	// --- Fetch by GUID ---
	fetchResp, err := client.Fetch(ctx, &isepv1.FetchRequest{
		Header:     &isepv1.RequestHeader{RequestId: "smoke-2", Tenant: "demo"},
		Collection: "users",
		Selector:   &isepv1.FetchRequest_Guid{Guid: guid},
	})
	if err != nil {
		return fmt.Errorf("Fetch RPC: %w", err)
	}
	recs := fetchResp.GetRecords()
	if len(recs) != 1 {
		return fmt.Errorf("expected 1 record, got %d", len(recs))
	}
	got := recs[0]

	// --- Assert round-trip fidelity ---
	if got.GetGuid() != guid {
		return fmt.Errorf("guid mismatch: stored %s, fetched %s", guid, got.GetGuid())
	}
	gotName := got.GetData().GetFields()["name"].GetStringValue()
	if gotName != "Ada Lovelace" {
		return fmt.Errorf("name mismatch: got %q", gotName)
	}
	gotExact := findExact(got.GetExact(), "account_balance")
	if gotExact == nil {
		return fmt.Errorf("exact field account_balance dropped on round-trip")
	}
	if gotExact.GetCanonical() != bigBalance {
		return fmt.Errorf("exact value lost fidelity: stored %s, fetched %s", bigBalance, gotExact.GetCanonical())
	}
	if gotExact.GetType() != isepv1.ExactType_INT64 {
		return fmt.Errorf("exact type changed: got %v", gotExact.GetType())
	}
	fmt.Printf("round-trip: name=%q account_balance(exact INT64)=%s\n", gotName, gotExact.GetCanonical())
	return nil
}

func findExact(fs []*isepv1.TypedField, path string) *isepv1.TypedField {
	for _, f := range fs {
		if f.GetPath() == path {
			return f
		}
	}
	return nil
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
