# Cookie developer entry points (macOS Apple Silicon host).
.PHONY: toolchain verify-goroot build test-host test-m00 test-m01 test-m02 test-m03 env clean graph

toolchain:
	./scripts/toolchain.sh

verify-goroot:
	./scripts/verify-goroot.sh

build:
	./scripts/build.sh

test-host: build # kernel/m00 embeds the user ELFs that build compiles
	. ./scripts/common.sh && go vet -unsafeptr=false ./platform/... ./arch/... ./cmd/... \
	  && GOOS=linux GOARCH=arm64 go vet -unsafeptr=false -framepointer=false ./shim/ ./kernel/... \
	  && go test ./platform/... ./arch/... ./shim/... ./kernel/linux/...

test-m00: build
	./scripts/test-m00.sh

test-m01: build
	./scripts/test-m01.sh

test-m02: build
	./scripts/test-m02.sh

test-m03: build
	./scripts/test-m03.sh

env:
	./scripts/env-record.sh

graph:
	GRAPHIFY_BACKEND=none graphify update .

clean:
	rm -rf build
