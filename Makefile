VERSION ?= 1.1.0
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo dev)
DATE    ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
PREFIX  ?= /usr/local
BINDIR  ?= $(PREFIX)/bin
MANDIR  ?= $(PREFIX)/share/man/man1

LDFLAGS := -s -w \
	-X main.vantaVersion=$(VERSION) \
	-X main.vantaCommit=$(COMMIT) \
	-X main.vantaBuildDate=$(DATE)

.PHONY: all build install uninstall test test-race vet fmt bench dist clean

all: build

build:
	# CGO_ENABLED=0: static binary, and Go's deadlock detector (channel
	# deadlock -> exit 2) does not fire in cgo-linked binaries on Linux.
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o vanta .

install: build
	install -d "$(DESTDIR)$(BINDIR)" "$(DESTDIR)$(MANDIR)"
	install -m 0755 vanta "$(DESTDIR)$(BINDIR)/vanta"
	install -m 0644 docs/vanta.1 "$(DESTDIR)$(MANDIR)/vanta.1"

uninstall:
	rm -f "$(DESTDIR)$(BINDIR)/vanta" "$(DESTDIR)$(MANDIR)/vanta.1"

test:
	go test ./...

test-race:
	go test -race -timeout 300s ./...

vet:
	go vet ./...

fmt:
	gofmt -w *.go

bench: build
	./vanta bench

dist:
	@mkdir -p dist
	GOOS=darwin  GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/vanta-darwin-arm64 .
	GOOS=darwin  GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/vanta-darwin-amd64 .
	GOOS=linux   GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/vanta-linux-amd64 .
	GOOS=linux   GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/vanta-linux-arm64 .
	cd dist && shasum -a 256 vanta-* > SHA256SUMS.txt

clean:
	rm -rf vanta dist
