WASMTIME_VERSION := v41.0.4
UNAME_S := $(shell uname -s)
UNAME_M := $(shell uname -m)

ifeq ($(UNAME_S),Darwin)
ifeq ($(UNAME_M),arm64)
WASMTIME_ARCHIVE := wasmtime-$(WASMTIME_VERSION)-aarch64-macos-c-api.tar.xz
else
WASMTIME_ARCHIVE := wasmtime-$(WASMTIME_VERSION)-x86_64-macos-c-api.tar.xz
endif
else ifeq ($(UNAME_S),Linux)
ifeq ($(UNAME_M),aarch64)
WASMTIME_ARCHIVE := wasmtime-$(WASMTIME_VERSION)-aarch64-linux-c-api.tar.xz
else
WASMTIME_ARCHIVE := wasmtime-$(WASMTIME_VERSION)-x86_64-linux-c-api.tar.xz
endif
endif

WASMTIME_URL := https://github.com/bytecodealliance/wasmtime/releases/download/$(WASMTIME_VERSION)/$(WASMTIME_ARCHIVE)
WASMTIME_DIR := host/third_party/wasmtime-c-api
COMPONENT_OUT := table_component.component.wasm
# wasm32-wasip2 emits a component directly (no `wasm-tools component new` step
# required). The output is plain `.wasm` but it carries component-model
# encoding — see `wasm-tools component wit` to inspect.
MODULE_OUT := component/target/wasm32-wasip2/release/table_component.wasm

TENGO_ENTRY := component/tengo/demo.tengo

.PHONY: all run tengo clean clean-all wasmtime component host

all: $(COMPONENT_OUT) host/host

# Direct Go-driven demo.
run: all
	./host/host $(COMPONENT_OUT)

# Tengo-driven demo. Same scenario, different driver.
tengo: all
	./host/host -script $(TENGO_ENTRY) $(COMPONENT_OUT)

component: $(COMPONENT_OUT)

$(COMPONENT_OUT): $(MODULE_OUT)
	cp $< $@

$(MODULE_OUT): component/src/lib.rs component/Cargo.toml component/wit/world.wit
	cd component && cargo build --release

host: host/host

HOST_GO_SRCS := host/main.go host/direct.go host/tengo.go host/wasmtime.go \
                host/wasmtime_shim.c host/wasmtime_shim.h \
                host/go.mod host/go.sum

host/host: $(WASMTIME_DIR)/lib/libwasmtime.dylib $(HOST_GO_SRCS)
	cd host && go build -o host .

# Linux-friendly fallback (the Makefile covers both .dylib and .so paths).
host/host-linux: $(WASMTIME_DIR)/lib/libwasmtime.so $(HOST_GO_SRCS)
	cd host && go build -o host .

wasmtime: $(WASMTIME_DIR)/lib/libwasmtime.dylib

$(WASMTIME_DIR)/lib/libwasmtime.dylib $(WASMTIME_DIR)/lib/libwasmtime.so:
	mkdir -p host/third_party
	cd host/third_party && \
		curl -fsSL -o wasmtime-c-api.tar.xz $(WASMTIME_URL) && \
		tar xf wasmtime-c-api.tar.xz && \
		rm wasmtime-c-api.tar.xz && \
		rm -rf wasmtime-c-api && \
		mv wasmtime-$(WASMTIME_VERSION)-* wasmtime-c-api

clean:
	rm -f $(COMPONENT_OUT) host/host
	rm -rf component/target

clean-all: clean
	rm -rf host/third_party
