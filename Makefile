.PHONY: build build-gateway build-netdock build-smoke-harness build-web docker-images docker-harness-layers test dev-api dev-web compile-example clean

BIN_DIR := bin

build:
	@mkdir -p $(BIN_DIR)
	go build -o $(BIN_DIR)/prismd ./cmd/prismd
	go build -o $(BIN_DIR)/prism ./cmd/prism
	go build -o $(BIN_DIR)/smoke-harness ./cmd/smoke-harness

build-gateway:
	@mkdir -p $(BIN_DIR)
	go build -o $(BIN_DIR)/model-gateway ./cmd/model-gateway

build-netdock:
	@mkdir -p $(BIN_DIR)
	go build -o $(BIN_DIR)/netdock-proxy ./cmd/netdock-proxy

build-smoke-harness:
	@mkdir -p $(BIN_DIR)
	go build -o $(BIN_DIR)/smoke-harness ./cmd/smoke-harness

build-web:
	cd web && npm install && npm run build

docker-images:
	docker build -f deploy/Dockerfile.model-gateway -t prismbench/model-gateway:local .
	docker build -f deploy/Dockerfile.netdock-proxy -t prismbench/netdock-proxy:local .
	docker build -f deploy/Dockerfile.smoke-harness -t prismbench/harness-smoke:local .

docker-harness-layers:
	docker build -f deploy/Dockerfile.harness-layer-smoke -t prismbench/harness-layer-smoke:local .
	docker build -f deploy/Dockerfile.harness-layer-codex -t prismbench/harness-layer-codex:local .

test:
	go test -race -count=1 ./internal/domain/... ./internal/compiler/... ./internal/store/... ./internal/api/... ./internal/runtime/... ./internal/telemetry/...

dev-api:
	go run ./cmd/prismd --addr :8420 --data-dir ./data --workspace . --web-dist ./web/dist

dev-web:
	cd web && npm run dev

compile-example:
	go run ./cmd/prism compile -f examples/experiments/g1-g4-ablation.yaml -o data/manifest.lock.json --workspace .

clean:
	rm -rf $(BIN_DIR)
