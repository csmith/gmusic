# Makefile

APP_ID = com.chameth.gmusic
PREFIX ?= $(HOME)/.local
BINDIR ?= $(PREFIX)/bin
DATADIR ?= $(PREFIX)/share

build:
	go build -ldflags="-X gioui.org/app.ID=$(APP_ID)" -o gmusic .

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

install: build
	install -Dm755 gmusic $(BINDIR)/gmusic
	install -Dm644 assets/$(APP_ID).svg $(DATADIR)/icons/hicolor/scalable/apps/$(APP_ID).svg
	install -d $(DATADIR)/applications
	sed 's|^Exec=.*|Exec=$(BINDIR)/gmusic|' assets/$(APP_ID).desktop > $(DATADIR)/applications/$(APP_ID).desktop

.PHONY: build verify test fmt install
