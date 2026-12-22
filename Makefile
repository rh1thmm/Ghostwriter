BINARY  := ghostwriter
BIN_DIR := $(HOME)/.local/bin
VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X github.com/drhythm/ghostwriter/internal/cli.Version=$(VERSION)

.PHONY: build test vet fmt check install clean

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o $(BINARY) .

test:
	go test ./...

vet:
	go vet ./...

fmt:
	gofmt -l -w .

check: vet test
	@test -z "$$(gofmt -l .)" || { echo "gofmt needed:"; gofmt -l .; exit 1; }

install: build
	mkdir -p $(BIN_DIR)
	cp $(BINARY) $(BIN_DIR)/.$(BINARY).new
	chmod 0755 $(BIN_DIR)/.$(BINARY).new
	mv -f $(BIN_DIR)/.$(BINARY).new $(BIN_DIR)/$(BINARY)
	@echo "installed $(BIN_DIR)/$(BINARY)"

clean:
	rm -f $(BINARY)
