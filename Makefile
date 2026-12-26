# Pinned so that a new linter release cannot break CI.
GOLANGCI_LINT := go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0

.PHONY: build test test-integration vet lint fmt cover run

build:
	go build -o bin/tailfix ./cmd/tailfix

test:
	go test ./...

# Runs the PostgreSQL state-store tests against the Compose postgres service.
test-integration:
	docker compose up -d --wait postgres
	TAILFIX_TEST_DATABASE_URL="postgres://tailfix:$${TAILFIX_POSTGRES_PASSWORD:-tailfix}@localhost:5432/tailfix?sslmode=disable" go test ./internal/adapters/state/... -count=1 -v

vet:
	go vet ./...

lint:
	$(GOLANGCI_LINT) run ./...

fmt:
	$(GOLANGCI_LINT) fmt ./...

cover:
	go test -coverprofile=coverage.out ./... && \
	go tool cover -func=coverage.out | tail -1 | awk '{pct=$$3+0; if (pct < 80) {print "Coverage " $$3 " is below 80%"; exit 1}}'

run:
	go run ./cmd/tailfix run --config config.yaml
