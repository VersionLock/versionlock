# versionlock, the command-line client of VersionLock's snapshot API.
#
#   make check                gofmt, vet and the tests
#   make build                bin/versionlock for this machine
#   make dist VERSION=1.0.0   release archives and checksums in dist/
#
# VERSIONLOCK_CONTRACTS=<VersionLock>/contracts/fixtures runs the tests on
# VersionLock's own fixtures and fails if testdata/contract is out of date.

VERSION ?= dev
LDFLAGS := -s -w -X github.com/VersionLock/versionlock/internal/cli.Version=$(VERSION)
TARGETS := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 freebsd/amd64

.PHONY: check fmt vet test build dist

check: fmt vet test

fmt:
	@test -z "$$(gofmt -l .)" || (gofmt -l . && false)

vet:
	go vet ./...

test:
	go test -count=1 ./...

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/versionlock ./cmd/versionlock

# One archive per platform, named without the version so that
# releases/latest/download/<name> works, and checksums.txt beside them.
dist:
	rm -rf dist && mkdir -p dist
	@set -e; for t in $(TARGETS); do \
		os=$${t%/*}; arch=$${t#*/}; exe=versionlock; \
		[ "$$os" = windows ] && exe=versionlock.exe; \
		mkdir -p dist/$$os-$$arch; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags "$(LDFLAGS)" -o dist/$$os-$$arch/$$exe ./cmd/versionlock; \
		tar -czf dist/versionlock_$${os}_$${arch}.tar.gz --owner=0 --group=0 --mtime=@0 -C dist/$$os-$$arch $$exe; \
		rm -r dist/$$os-$$arch; \
		echo "dist/versionlock_$${os}_$${arch}.tar.gz"; \
	done
	cd dist && sha256sum *.tar.gz > checksums.txt
