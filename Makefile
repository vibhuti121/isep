# ISEP Makefile. Doubles as runnable docs for the build/run loop.
#
# One-time tool setup (run once on this machine):
#   brew install protobuf
#   go install google.golang.org/protobuf/cmd/protoc-gen-go@latest
#   go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@latest
#   # ensure ~/go/bin is on PATH so protoc finds the gen plugins
#
# End-to-end demo (background the first two):
#   make run-db      # 1. start Postgres + MongoDB
#   make build       # 2. compile core + both adapters + smoke
#   make run-core    # 3. start the engine (spawns BOTH adapters itself)
#   make demo        # 4. run the smoke client → expect PASS

MODULE      := github.com/vibhuti121/isep
GOBIN       := $(shell go env GOPATH)/bin
BIN         := bin
PG_DSN      ?= postgres://isep:isep@localhost:5432/isep?sslmode=disable
MONGO_URI   ?= mongodb://localhost:27017/isep
export ISEP_PG_DSN    := $(PG_DSN)
export ISEP_MONGO_URI := $(MONGO_URI)

.PHONY: proto build run-db run-pg run-core demo qa clean tools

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

## build: compile core, both adapters, and smoke client into bin/
build:
	@mkdir -p $(BIN)
	go build -o $(BIN)/isep-core             ./core
	go build -o $(BIN)/isep-adapter-postgres ./adapters/postgres
	go build -o $(BIN)/isep-adapter-mongo    ./adapters/mongo
	go build -o $(BIN)/isep-smoke            ./examples/smoke
	@echo "built → $(BIN)/"

## run-db: start Postgres + MongoDB in the background and wait for health
run-db:
	docker compose up -d
	@echo "waiting for databases to be healthy..."
	@until [ "$$(docker inspect -f '{{.State.Health.Status}}' isep-postgres 2>/dev/null)" = "healthy" ]; do sleep 1; done
	@until [ "$$(docker inspect -f '{{.State.Health.Status}}' isep-mongo 2>/dev/null)" = "healthy" ]; do sleep 1; done
	@echo "postgres ready on :5432, mongo ready on :27017"

## run-pg: alias kept for muscle memory — brings up BOTH dbs now
run-pg: run-db

## run-core: start the engine (it spawns BOTH adapters from bin/)
run-core: build
	ISEP_PG_ADAPTER=$(BIN)/isep-adapter-postgres \
	ISEP_MONGO_ADAPTER=$(BIN)/isep-adapter-mongo \
	./$(BIN)/isep-core

## demo: run the smoke client against a running core
demo: build
	./$(BIN)/isep-smoke

## qa: the gate — build, vet, and run unit tests
qa:
	go build ./...
	go vet ./...
	go test ./...
	@echo "QA passed"

## clean: remove built binaries
clean:
	rm -rf $(BIN)
