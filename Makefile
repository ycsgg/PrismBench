.PHONY: build build-prism build-prismtraj build-tooldock build-gateway build-netdock build-smoke-harness build-web docker-images docker-harnesses docker-harness-layers test up dev-api dev-web clean

BIN_DIR        := bin
TOOLDOCK_DIR   ?= ../ToolDock
PRISMTRAJ_DIR  ?= ../PrismTraj
PRISM_ADDR     ?= 127.0.0.1:8420
PRISMTRAJ_HOST ?= 127.0.0.1
PRISMTRAJ_PORT ?= 8430
DATA_DIR       ?= ./data

build: build-prism build-prismtraj

build-prism:
	@mkdir -p $(BIN_DIR)
	go build -o $(BIN_DIR)/prismd.new ./cmd/prismd && mv $(BIN_DIR)/prismd.new $(BIN_DIR)/prismd
	go build -o $(BIN_DIR)/prism-shim.new ./cmd/prism-shim && mv $(BIN_DIR)/prism-shim.new $(BIN_DIR)/prism-shim
	go build -o $(BIN_DIR)/prism ./cmd/prism
	go build -o $(BIN_DIR)/smoke-harness ./cmd/smoke-harness

build-prismtraj:
	@if [ ! -d "$(PRISMTRAJ_DIR)" ]; then \
		echo "ERROR: PrismTraj dependency not found at '$(PRISMTRAJ_DIR)'."; \
		echo "Clone it first: git clone https://github.com/ycsgg/PrismTraj.git $(PRISMTRAJ_DIR)"; \
		exit 1; \
	fi
	@mkdir -p $(BIN_DIR)
	@if [ ! -d "$(PRISMTRAJ_DIR)/web/node_modules" ]; then \
		(cd "$(PRISMTRAJ_DIR)/web" && npm ci); \
	fi
	$(MAKE) -C "$(PRISMTRAJ_DIR)" build
	cp "$(PRISMTRAJ_DIR)/bin/prismtraj" "$(BIN_DIR)/prismtraj.new" && mv "$(BIN_DIR)/prismtraj.new" "$(BIN_DIR)/prismtraj"
	chmod +x "$(BIN_DIR)/prismtraj"

build-tooldock:
	@if [ ! -d "$(TOOLDOCK_DIR)" ]; then \
		echo "ERROR: ToolDock dependency not found at '$(TOOLDOCK_DIR)'."; \
		echo "Clone it first: git clone https://github.com/ycsgg/ToolDock.git $(TOOLDOCK_DIR)"; \
		exit 1; \
	fi
	$(MAKE) -C "$(TOOLDOCK_DIR)" build
	cd "$(TOOLDOCK_DIR)" && CGO_ENABLED=0 GOOS=linux GOARCH=$$(go env GOARCH) go build -o bin/toolbus-mcp-linux-$$(go env GOARCH) ./cmd/toolbus-mcp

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
	cd web && npm ci && npm run build

docker-images:
	docker build -f deploy/Dockerfile.model-gateway -t prismbench/model-gateway:local .
	docker build -f deploy/Dockerfile.netdock-proxy -t prismbench/netdock-proxy:local .
	docker build -f deploy/Dockerfile.smoke-harness -t prismbench/harness-smoke:local .

docker-harnesses:
	docker build -f deploy/Dockerfile.harness-claude-code -t prismbench/harness-claude-code:v0 .
	docker build -f deploy/Dockerfile.harness-codex-cli -t prismbench/harness-codex-cli:v0 .

docker-harness-layers:
	docker build -f deploy/Dockerfile.harness-layer-smoke -t prismbench/harness-layer-smoke:local .
	docker build -f deploy/Dockerfile.harness-layer-codex -t prismbench/harness-layer-codex:local .

test:
	go test -race -count=1 ./internal/... ./cmd/prism/... ./cmd/prismd/...

up:
	@test -x "$(BIN_DIR)/prismd" || (echo "Missing $(BIN_DIR)/prismd — run 'make build' first"; exit 1)
	@test -x "$(BIN_DIR)/prism-shim" || (echo "Missing $(BIN_DIR)/prism-shim — run 'make build' first"; exit 1)
	@test -x "$(BIN_DIR)/prismtraj" || (echo "Missing $(BIN_DIR)/prismtraj — run 'make build' first"; exit 1)
	@test -x "$(TOOLDOCK_DIR)/bin/tooldock" || (echo "Missing $(TOOLDOCK_DIR)/bin/tooldock — run 'make build-tooldock' first"; exit 1)
	@trap 'kill 0' INT TERM EXIT; \
		./$(BIN_DIR)/prismtraj --host $(PRISMTRAJ_HOST) --port $(PRISMTRAJ_PORT) & \
		./$(BIN_DIR)/prismd \
			--addr $(PRISM_ADDR) \
			--data-dir $(DATA_DIR) \
			--workspace . \
			--web-dist ./web/dist \
			--shim-bin ./$(BIN_DIR)/prism-shim \
			--tooldock-bin $(TOOLDOCK_DIR)/bin/tooldock \
			--prismtraj-url http://$(PRISMTRAJ_HOST):$(PRISMTRAJ_PORT) & \
		wait

dev-api:
	go run ./cmd/prismd --addr $(PRISM_ADDR) --data-dir $(DATA_DIR) --workspace . --web-dist ./web/dist --tooldock-bin $(TOOLDOCK_DIR)/bin/tooldock --prismtraj-url http://$(PRISMTRAJ_HOST):$(PRISMTRAJ_PORT)

dev-web:
	cd web && npm run dev

clean:
	rm -rf $(BIN_DIR)
