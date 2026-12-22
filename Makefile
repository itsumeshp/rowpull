.PHONY: build up down check test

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
