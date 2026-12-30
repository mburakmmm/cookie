# Cookie developer entry points (macOS Apple Silicon host).
SHELL := /bin/bash
.PHONY: dev kernel test-m08 release quick gate full host-tests toolchain verify-goroot build test-host test-m00 test-m01 test-m02 test-m03 test-m04 test-m05 test-m06 test-m07 env clean graph

toolchain:
	./scripts/toolchain.sh

verify-goroot:
	./scripts/verify-goroot.sh

build:
	./scripts/build.sh

# Test tiers (scripts/tier.sh): quick = every edit, gate = before a push,
# full = milestone close (the evidence run, also CI nightly / tags).
dev: # every edit: all suites on the Mac's CPU (HVF)
	./scripts/tier.sh dev

quick:
	./scripts/tier.sh quick

kernel: # the release image alone, build/release: no test inputs, no network
	./scripts/build-release.sh

release: kernel # dist/cookie-kernel-<VERSION>-arm64 (CHANNEL, KEY: scripts/release.sh)
	./scripts/release.sh

gate:
	./scripts/tier.sh gate

deep:
	./scripts/tier.sh deep

full:
	./scripts/tier.sh full

test-host: build # kernel/m00 embeds the user ELFs that build compiles
	$(MAKE) -s host-tests

host-tests:
	. ./scripts/common.sh && go vet -unsafeptr=false ./platform/... ./arch/... ./cmd/... \
	  && GOOS=linux GOARCH=arm64 go vet -unsafeptr=false -framepointer=false $$([ -f kernel/m00/payload/arm64/initramfs/initramfs.cpio ] || echo "-tags nopayload") ./shim/ ./kernel/... \
	  && GOOS=linux GOARCH=amd64 go vet -unsafeptr=false -framepointer=false -tags nopayload ./platform/... ./arch/... ./shim/ ./kernel/... \
	  && go test -tags hosttest ./platform/... ./arch/... ./cmd/... ./shim/... ./kernel/linux/... ./kernel/net/... ./kernel/usb/... ./kernel/ps2/... ./kernel/nvme/... ./kernel/ahci/... ./kernel/intelnet/...
	@if arch -x86_64 true 2>/dev/null; then . ./scripts/common.sh && GOARCH=amd64 go test -tags hosttest ./platform/... ./shim/... ./kernel/linux/...; \
	  else echo "SKIP amd64 host tests: this machine does not run x86-64 programs"; fi

test-m00: build
	./scripts/test-m00.sh

test-m01: build
	./scripts/test-m01.sh

test-m02: build
	./scripts/test-m02.sh

test-m03: build
	./scripts/test-m03.sh

test-m04: build
	./scripts/test-m04.sh

test-m05: build
	./scripts/test-m05.sh

test-m06: build
	./scripts/test-m06.sh

test-m07: build
	./scripts/test-m07.sh

test-m08: build
	./scripts/test-m08.sh

env:
	./scripts/env-record.sh

graph:
	GRAPHIFY_BACKEND=none graphify update .

clean:
	rm -rf build
