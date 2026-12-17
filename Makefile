BINARY := pgadmin-bridge
GO     := go

.PHONY: all build run test lint fmt docker clean help

all: lint test build

## build: build the binary into bin/
build:
	$(GO) build -trimpath -o bin/$(BINARY) ./cmd/$(BINARY)

## run: run the bridge from source, data in ./data
run:
	$(GO) run ./cmd/$(BINARY)

## test: run every test with the race detector
test:
	$(GO) test -race -shuffle=on -coverprofile=coverage.out ./...

## lint: run golangci-lint with the repository's config
lint:
	golangci-lint run ./...

## fmt: format the code and apply the fixes the linters can make
fmt:
	golangci-lint run --fix ./...

## docker: build the container image
docker:
	docker build -t ghcr.io/malinatrash/$(BINARY):dev .

## clean: remove build and test output
clean:
	rm -rf bin coverage.out coverage.html

## help: list the targets
help:
	@sed -n 's/^## //p' $(MAKEFILE_LIST)
