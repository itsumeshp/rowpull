.PHONY: build up down check test demo dist

build:
	go build -o bin/rowpull ./cmd/rowpull

# Starts the throwaway MySQL on 127.0.0.1:33306 and waits until it is ready.
up:
	docker compose up -d --wait

down:
	docker compose down

check:
	test -z "$$(gofmt -l .)"
	go vet ./...
	go build ./...

# -v makes skipped integration tests visible when MySQL is not running.
# Set ROWPULL_REQUIRE_MYSQL=1 to fail instead of skipping.
test: check
	go test -race -count=1 -v ./...

# Shows the whole story with the fake shop, and fails if a step misbehaves. Needs 'make up'.
# It creates two databases of its own and drops them at the end.
demo:
	go run ./internal/demo

# Release archives for every platform, with checksums, in dist/. The names have no
# version, so that the link to the latest release in the README stays the same.
VERSION ?= dev
PLATFORMS := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64

dist:
	@test ! -e dist || { echo "dist/ already exists, move it away first"; exit 1; }
	@set -e; for p in $(PLATFORMS); do \
	  os=$${p%/*}; arch=$${p#*/}; bin=rowpull; \
	  if [ $$os = windows ]; then bin=rowpull.exe; fi; \
	  dir=dist/build/$${os}_$$arch; mkdir -p $$dir; cp LICENSE README.md $$dir/; \
	  CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath \
	    -ldflags "-s -w -X main.version=$(VERSION)" -o $$dir/$$bin ./cmd/rowpull; \
	  tar -C $$dir -czf dist/rowpull_$${os}_$$arch.tar.gz $$bin LICENSE README.md; \
	  echo "built $$os/$$arch"; \
	done
	@cd dist && sha256sum *.tar.gz > checksums.txt
