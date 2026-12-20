# Checks for trellis's own code. CI runs these targets, except the Docker tests.

GOLANGCI_VERSION := $(shell cat archtest/golangci/VERSION)
LINT_CONFIG      := $(CURDIR)/archtest/golangci/config.yml

.PHONY: help check test-short fmt-check tidy-check lint lint-archtest lint-scaffold test test-archtest test-scaffold golangci-lint stop-store perf

help: ## List the targets
	@grep -E '^[a-z-]+:.*## ' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "  %-15s %s\n", $$1, $$2}'

check: fmt-check tidy-check lint test ## Everything, including the Docker tests CI skips

fmt-check: ## Fail on Go files gofmt would change (testdata's fixtures are exempt)
	@files=$$(gofmt -l $$(find archtest scaffold -name '*.go' -not -path '*/testdata/*')); \
		[ -z "$$files" ] || { echo "gofmt would change:"; echo "$$files"; exit 1; }

tidy-check: ## Fail when go mod tidy would change a go.mod or go.sum
	cd archtest && go mod tidy -diff
	cd scaffold && go mod tidy -diff

lint: lint-archtest lint-scaffold ## Lint both modules with the shared configuration

lint-archtest: golangci-lint
	cd archtest && golangci-lint run --config $(LINT_CONFIG) ./...

lint-scaffold: golangci-lint
	cd scaffold && golangci-lint run --config $(LINT_CONFIG) ./...
	cd scaffold && golangci-lint run --config $(LINT_CONFIG) --build-tags tenancy ./...

test: test-archtest test-scaffold ## Test both modules (the tests start PostgreSQL and the object store in Docker)

test-short: ## The fast tier: both modules' tests that need no Docker and build no project
	cd archtest && go test -short -count=1 ./...
	cd scaffold && go test -short -count=1 .

test-archtest:
	cd archtest && go test -count=1 ./...

# Uses TEST_DATABASE_URL and TEST_STORAGE_URL when set; otherwise
# postgrestest and storagetest start their containers, and keep them. The
# scaffold's own tests build and test whole projects, more than go test's
# default 10 minutes on a busy machine.
test-scaffold:
	cd scaffold && go test -count=1 -timeout 30m ./...
	cd scaffold && go test -count=1 -tags tenancy ./overlay/...

# Measures what a service's background machinery costs as its modules grow
# (scaffold/perf_test.go): minutes per size. PERF_MODULES, PERF_PROCESS,
# PERF_POOL and PERF_IDLE choose what to measure.
perf: ## Measure idle load, event latency and requests under a burst of jobs
	cd scaffold && TRELLIS_PERF=1 go test -count=1 -run TestPerf -v -timeout 120m .

stop-store: ## Remove the test containers: the object store and scripts/test-store.sh's
	docker ps -aq --filter name=storagetest-garage- | xargs docker rm -f >/dev/null 2>&1 || true
	docker rm -f trellis-test-store >/dev/null 2>&1 || true

golangci-lint: # the pinned version, which the lint rules depend on
	@v=$$(golangci-lint version --short 2>/dev/null); [ "$$v" = "$(GOLANGCI_VERSION)" ] || { \
		echo "need golangci-lint $(GOLANGCI_VERSION) (have: $${v:-none}):"; \
		echo "  go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v$(GOLANGCI_VERSION)"; \
		exit 1; }
