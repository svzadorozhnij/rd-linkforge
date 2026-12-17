.DEFAULT_GOAL := check

.PHONY: check
check: vet lint test ## Run every gate CI runs

.PHONY: build
build: ## Compile all packages in the workspace
	go build ./...
	cd pkg && go build ./...

.PHONY: test
test: ## Run tests with the race detector
	go test -race -p 1 ./... # the database tests of several packages share one database
	cd pkg && go test -race ./...

.PHONY: cover
cover: ## Report test coverage; needs the databases, see README
	go test -p 1 -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out
	cd pkg && go test -coverprofile=coverage.out ./... && go tool cover -func=coverage.out

.PHONY: bench
bench: ## Run benchmarks
	cd pkg && go test -run '^$$' -bench . -benchmem ./...

.PHONY: load
load: ## Load test of a redirect: make load URL=http://localhost:8080/hello1
	@test -n "$(URL)" || { echo "usage: make load URL=http://localhost:8080/CODE [RATE=5000] [DURATION=30s]"; exit 2; }
	echo "GET $(URL)" | go run github.com/tsenart/vegeta/v12@v12.12.0 attack \
		-rate=$(or $(RATE),5000) -duration=$(or $(DURATION),30s) -redirects=-1 \
		| go run github.com/tsenart/vegeta/v12@v12.12.0 report

.PHONY: vet
vet: ## Run go vet
	go vet ./...
	cd pkg && go vet ./...

.PHONY: lint
lint: ## Run golangci-lint (install: brew install golangci-lint)
	golangci-lint run
	cd pkg && golangci-lint run

.PHONY: tidy
tidy: ## Tidy every module in the workspace
	go mod tidy
	cd pkg && go mod tidy
	go work sync

.PHONY: help
help: ## List targets
	@grep -hE '^[a-z-]+:.*?## ' $(MAKEFILE_LIST) | awk -F':.*?## ' '{printf "  %-8s %s\n", $$1, $$2}'
