# wasm-test-wasmtime-go-cbind

Proof of concept showing a Go host loading a stateful **WASI Preview 2 component**
through the wasmtime C API + cgo, with only string-typed arguments and a single
resource type — no clocks, no filesystems, no composite types.

It mirrors a small slice of the
[`@milaboratories/pframes-rs-wasi`](https://www.npmjs.com/package/@milaboratories/pframes-rs-wasi)
surface (see [`core/pframes-rs/packages/wasip2/wit/world.wit`](../../core/pframes-rs/packages/wasip2/wit/world.wit)):

```wit
resource table {
  from-json:    static func(spec-json: string) -> result<table, string>;
  find-column:  func(selector-json: string) -> result<string, string>;
  always-panic: static func(message: string) -> string;
}
```

`from-json` parses a JSON spec and returns a guest-owned `table` resource;
`find-column` runs against a borrowed `table`; `always-panic` is a deliberate
trap-trigger so we can see how guest panics surface to the Go host. Everything
is JSON-on-the-wire, so the host stays oblivious to the semantic shape of the
data.

## Layout

```
component/                 # Rust WASI p2 component (cdylib + wit-bindgen)
  wit/world.wit            # interface definition
  src/lib.rs               # mock table impl (serde_json)
  Cargo.toml
  .cargo/config.toml       # pins target = wasm32-unknown-unknown
host/                      # Go host (cgo against wasmtime C API)
  main.go                  # demo: load + call from-json + find-column
  wasmtime_shim.{h,c}      # tiny C shim around wasmtime_component_val_t
  go.mod
  third_party/
    wasmtime-c-api/        # downloaded by `make wasmtime` (.gitignored)
Makefile
table_component.component.wasm   # build output (.gitignored)
```

## Why `wasm32-unknown-unknown` instead of `wasm32-wasip2`

We want the Go host to do as little WASI plumbing as possible. Building the
guest as `wasm32-unknown-unknown` and wrapping the resulting core module with
`wasm-tools component new` produces a component with **zero external imports** —
verified via `wasm-tools print`. That means the host only needs to:

  * compile + instantiate the component,
  * marshal `string` and resource handles in/out of `wasmtime_component_val_t`.

Switching the guest to `wasm32-wasip2` would require either calling
`wasmtime_component_linker_add_wasip2` (already exposed in v41 of the C API)
or stubbing each of the WASI p2 interfaces by hand. The shim has hooks for
either; for this PoC the no-import path is the cleanest demonstration that
"WASI p2 component → Go via wasmtime C bindings" works without any p2 host
implementation in Go.

## Prerequisites

- Rust toolchain with the `wasm32-unknown-unknown` target
  (`rustup target add wasm32-unknown-unknown`)
- [`wasm-tools`](https://github.com/bytecodealliance/wasm-tools)
  (`cargo install wasm-tools`)
- Go 1.24+ with cgo (`xcode-select --install` on macOS for the toolchain)
- `make`, `curl`, `tar`

## Build & run

```sh
make wasmtime    # one-time: downloads wasmtime v41 C API (~10MB) into host/third_party/
make run         # builds component + Go host, then runs the demo
```

Sample output:

```
>> from-json({"columns":[{"name":"sample_id","type":"i32"},{"name":"barcode","type":"string"},{"name":"counts","type":"f64"}]})
   -> table resource handle acquired
>> find-column({"name":"sample_id"})
   ok:  {"index":0,"name":"sample_id","type":"i32"}
>> find-column({"name":"counts"})
   ok:  {"index":2,"name":"counts","type":"f64"}
>> find-column({"name":"missing"})
   err: column 'missing' not found
>> always-panic("everything is on fire")
   trap: call: error while executing at wasm backtrace:
    0:   0xc6b9 - <unknown>!<wasm function 167>
    ...
   Caused by:
       wasm trap: wasm `unreachable` instruction executed
>> find-column({"name":"sample_id"})  [post-trap]
   call error: call: wasm trap: cannot enter component instance
drop: wasm trap: cannot enter component instance
```

### What guest panics look like

`always-panic` does `panic!("{}", message)`. Under the release profile's
`panic = "abort"` setting, Rust's panic compiles to LLVM `unreachable`,
which becomes the wasm `unreachable` instruction — i.e. a trap. On the host
side that surfaces as a non-NULL `wasmtime_error_t*` from
`wasmtime_component_func_call`, which we wrap into a Go error.

Two consequences worth noting:

  * **No `result<>` wrapping is needed** to observe the failure. The error
    comes out of `func_call` directly, regardless of the WIT return type.
  * **The instance is poisoned after a trap.** The post-trap `find-column`
    call in the sample output errors with `wasm trap: cannot enter component
    instance`, and the same message comes back from the deferred
    `wasmtime_component_resource_any_drop` of the `table`. Once a component
    traps, every subsequent call into it (including resource destructors!)
    fails with that message. Recovery means rebuilding the store and
    re-instantiating; you can't "catch" the panic and keep using the
    instance.

If you want recoverable, structured errors out of the guest, return
`result<_, string>` (or a richer error variant) and `?`-propagate inside
the guest instead of panicking — `find-column` already demonstrates that
path.

## How the Go side talks to the C API

The wasmtime component-model C API surface is mostly tractable from cgo —
opaque pointers (`wasmtime_component_t`, `wasmtime_component_linker_t`,
`wasmtime_component_resource_any_t`, …) and small public structs
(`wasmtime_component_instance_t`, `wasmtime_component_func_t`).

The pain point is `wasmtime_component_val_t`: a tagged union with a
`kind` byte plus a `union` payload (string, list, record, result, resource, …).
Reaching into a C union from cgo is awkward and brittle, so this PoC
exposes a pinhole through `wasmtime_shim.{h,c}`:

  * `shim_val_set_string` / `shim_val_string_data` / `shim_val_string_size`
  * `shim_val_set_resource` / `shim_val_resource` / `shim_val_take_resource`
  * `shim_val_result_is_ok` / `shim_val_result_inner`
  * `shim_val_array_new` / `_free` / `_at` / `shim_val_kind`

The shim is intentionally tiny — it doesn't add abstractions, just gives Go
typed accessors for the union slots actually used here. Everything else
(`wasm_engine_new`, `wasmtime_component_new`,
`wasmtime_component_linker_instantiate`,
`wasmtime_component_get_export_index`,
`wasmtime_component_instance_get_func`,
`wasmtime_component_func_call`,
`wasmtime_component_func_post_return`,
`wasmtime_component_resource_any_clone` / `_drop` / `_delete`)
is called directly from Go via cgo.

## Notes on extending past strings

If you want to support more pframes-rs-style methods:

1. **More string-only methods** — extend `world.wit` and add bindings; no
   host changes needed.
2. **More primitive arg types** (`u32`, `bool`, …) — extend the shim with
   `shim_val_set_u32` / `shim_val_get_u32` and add a Go helper. Each new kind
   needs three accessors (set, kind check, get).
3. **Composite types** (records, lists, options) — at this point, generating
   the marshaling code from the WIT (e.g. via a `wit-bindgen-go-cgo` style tool)
   probably becomes worth more than hand-writing each shim slot. The shim's
   `wasmtime_component_val_t`-based plumbing scales, but writing it manually
   for nested types gets tedious quickly.
4. **WASI imports** — call `wasmtime_component_linker_add_wasip2(linker)` from
   Go before instantiating. That gives you the entire `wasi:cli`, `wasi:io`,
   `wasi:filesystem`, `wasi:clocks`, … set with wasmtime's built-in
   implementations, which is much less work than reimplementing them in Go.

## Cleaning up

```sh
make clean       # removes build outputs
make clean-all   # also wipes the vendored wasmtime C API
```
