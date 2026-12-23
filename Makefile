GO ?= go
NFPM ?= nfpm
DIST ?= dist
# The release workflow sets this from the tag.
VERSION ?= 0.1.0
export VERSION

.PHONY: all build build-cli build-desktop run desktop test test-desktop vet deb tools clean

all: build

build: build-cli build-desktop

build-cli:
	mkdir -p $(DIST)
	CGO_ENABLED=1 $(GO) build -trimpath -o $(DIST)/klip ./cmd/klip

build-desktop:
	mkdir -p $(DIST)
	CGO_ENABLED=1 $(GO) build -trimpath -tags "desktop production" -ldflags "-s -w" -o $(DIST)/klip-desktop ./cmd/klip-desktop

run:
	$(GO) run ./cmd/klip run

desktop:
	$(GO) run -tags desktop ./cmd/klip-desktop

test:
	$(GO) test ./...

test-desktop:
	$(GO) test -tags desktop ./...

vet:
	$(GO) vet ./...

# Requires nfpm and the GTK4/WebKitGTK 6.0 development packages.
deb: build
	@command -v $(NFPM) >/dev/null 2>&1 || { echo "nfpm not found; run 'make tools'" >&2; exit 1; }
	mkdir -p $(DIST)
	$(NFPM) package --config packaging/nfpm.yaml --packager deb --target $(DIST)

# Install pinned packaging and Wails helper tools. The build itself uses Go.
tools:
	$(GO) install github.com/goreleaser/nfpm/v2/cmd/nfpm@v2.49.2

clean:
	rm -rf $(DIST)
