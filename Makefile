# SPDX-License-Identifier: AGPL-3.0-or-later
# The version is internal/version/VERSION (embedded in the binary); only the commit is injected.
VERSION := $(shell cat internal/version/VERSION)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
PKG     := github.com/cforqol/strata/internal/version
LDFLAGS := -s -w -X $(PKG).Commit=$(COMMIT)

.PHONY: build test cover lint vet perf bench clean
build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/strata ./cmd/strata
test:
	go test -race ./...
cover:
	go test -race -coverpkg=./... -coverprofile=coverage.out ./... && go tool cover -func=coverage.out | tail -1
perf:
	STRATA_PERF=1 go test -count=1 -run TestPerfTargets -v ./internal/core
	STRATA_PERF=1 go test -count=1 -run TestPerfSearchAndHistory -v ./internal/index
bench:
	go test -run xxx -bench . -benchtime 1x ./internal/core
vet:
	go vet ./...
lint:
	golangci-lint run
clean:
	rm -rf bin dist coverage.out
