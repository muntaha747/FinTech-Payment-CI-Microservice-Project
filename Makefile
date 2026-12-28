APP := payment-service
PKG := ./cmd/payment-service

.PHONY: build run test vet fmt check docker-build

build:
	go build -trimpath -ldflags="-s -w" -o bin/$(APP) $(PKG)

run:
	go run $(PKG)

test:
	go test ./... -race -count=1

vet:
	go vet ./...

fmt:
	gofmt -w cmd internal

check: fmt vet test

# The Dockerfile is written and owned by the repo owner.
docker-build:
	docker build -t fintech-payment-service:local .
