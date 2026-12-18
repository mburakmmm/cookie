# Cookie developer entry points (macOS Apple Silicon host).
.PHONY: toolchain verify-goroot build test-host test-m00 env clean graph

toolchain:
	./scripts/toolchain.sh

verify-goroot:
	./scripts/verify-goroot.sh

build:
	./scripts/build.sh

test-host:
	. ./scripts/common.sh && go vet -unsafeptr=false ./platform/... ./arch/... ./cmd/... ./kernel/... \
	  && GOOS=linux GOARCH=arm64 go vet -unsafeptr=false -framepointer=false ./shim/ \
	  && go test ./platform/... ./arch/... ./shim/...

test-m00: build
	./scripts/test-m00.sh

env:
	./scripts/env-record.sh

graph:
	GRAPHIFY_BACKEND=none graphify update .

clean:
	rm -rf build
