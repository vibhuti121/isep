# ISEP walking-skeleton Makefile. Doubles as runnable docs for the build/run loop.
#
# One-time tool setup (run once on this machine):
#   brew install protobuf
#   go install google.golang.org/protobuf/cmd/protoc-gen-go@latest
#   go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@latest
#   # ensure ~/go/bin is on PATH so protoc finds the gen plugins
#
# End-to-end demo (three terminals or background the first two):
#   make run-pg      # 1. start Postgres
#   make build       # 2. compile core + adapter + smoke
#   make run-core    # 3. start the engine (spawns the adapter itself)
#   make demo        # 4. run the smoke client → expect PASS

MODULE      := github.com/vibhuti121/isep
GOBIN       := $(shell go env GOPATH)/bin
BIN         := bin
PG_DSN      ?= postgres://isep:isep@localhost:5432/isep?sslmode=disable
export ISEP_PG_DSN := $(PG_DSN)

.PHONY: proto build run-pg run-core demo qa clean tools

## proto: regenerate Go stubs from spec/*.proto into spec/gen/isepv1
proto:
	protoc -I spec \
		--go_out=. --go_opt=module=$(MODULE) \
		--go-grpc_out=. --go-grpc_opt=module=$(MODULE) \
		spec/*.proto
	@echo "generated → spec/gen/isepv1/"

## tools: install the protoc Go plugins (one-time)
tools:
	go install google.golang.org/protobuf/cmd/protoc-gen-go@latest
	go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@latest

## build: compile core, postgres adapter, and smoke client into bin/
build:
	@mkdir -p $(BIN)
	go build -o $(BIN)/isep-core            ./core
	go build -o $(BIN)/isep-adapter-postgres ./adapters/postgres
	go build -o $(BIN)/isep-smoke           ./examples/smoke
	@echo "built → $(BIN)/"

## run-pg: start Postgres in the background and wait for health
run-pg:
	docker compose up -d
	@echo "waiting for postgres to be healthy..."
	@until [ "$$(docker inspect -f '{{.State.Health.Status}}' isep-postgres 2>/dev/null)" = "healthy" ]; do sleep 1; done
	@echo "postgres ready on :5432"

## run-core: start the engine (it spawns the adapter from bin/)
run-core: build
	ISEP_PG_ADAPTER=$(BIN)/isep-adapter-postgres ./$(BIN)/isep-core

## demo: run the smoke client against a running core
demo: build
	./$(BIN)/isep-smoke

## qa: the gate — build everything and vet it
qa:
	go build ./...
	go vet ./...
	@echo "QA passed"

## clean: remove built binaries
clean:
	rm -rf $(BIN)
