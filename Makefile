# Makefile

build:
	go build -o gmusic .

# Non-mutating checks: report problems, never rewrite source files.
verify: build
	go vet ./...
	staticcheck ./...
	@test -z "$$(gofmt -l .)" || { echo "gofmt needed on:"; gofmt -l .; exit 1; }
	go test ./...

test:
	go test ./...

# Format sources in place (not part of verify).
fmt:
	gofmt -w .
