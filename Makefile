.PHONY: build test vet lint cover run

build:
	go build -o bin/tailfix ./cmd/tailfix

test:
	go test ./...

vet:
	go vet ./...

lint:
	golangci-lint run ./...

cover:
	go test -coverprofile=coverage.out ./... && \
	go tool cover -func=coverage.out | tail -1 | awk '{pct=$$3+0; if (pct < 80) {print "Coverage " $$3 " is below 80%"; exit 1}}'

run:
	go run ./cmd/tailfix run --config config.yaml
