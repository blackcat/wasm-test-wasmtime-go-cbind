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
component/                       # Rust WASI p2 component (ships only the .wasm)
  wit/world.wit                  # interface definition (resource + 3 methods)
  src/lib.rs                     # mock table impl (serde_json)
  Cargo.toml
  .cargo/config.toml             # pins target = wasm32-wasip2
  tengo/
    demo.tengo                   # example consumer — uses runtime introspection;
                                 # NOT shipped with the Rust release (lives here
                                 # purely as a runnable example)
host/                            # Go host (cgo against wasmtime C API)
  main.go                        # CLI: direct vs Tengo mode dispatch
  direct.go                      # Go-driven demo (hardcodes the API)
  tengo.go                       # Tengo runtime + `wasi` builtin + auto-discovery
  wasmtime.go                    # cgo + Component / Resource / Value / Schema
  wasmtime_shim.{h,c}            # C shim: val union + component-type union access
  go.mod, go.sum
  third_party/
    wasmtime-c-api/              # downloaded by `make wasmtime` (.gitignored)
Makefile
table_component.component.wasm   # build output (.gitignored)
```

## Coupling, by design

Three moving parts that release on different cadences. The Go host
introspects the loaded component via wasmtime's component-type API rather
than reading `world.wit`, for three reasons:

1. **The `.wasm` is the source of truth, not the `.wit` file.**
   `world.wit` is a build-time input to the Rust component. After
   `wasm-tools component new` runs, the canonical type info is encoded
   into a `component-type:*` custom section inside the `.wasm` itself —
   exactly what `wasmtime_component_type_export_nth` reads. If anyone
   hand-edits `world.wit` without rebuilding, or rebuilds without updating
   it, the `.wasm` wins. Introspecting the compiled artifact gives the
   truth a script will actually be calling.

2. We could embed the source `.wit` redundantly, but **the type info is
   already in the `.wasm`**, so reading from there is more direct (and is
   what `wasm-tools component wit` itself does to reconstruct the surface
   text).

3. **No WIT parser in Go, and we don't need one.** wasmtime has already
   parsed the binary type encoding when it loads the component; the C API
   hands us a normalized type tree. Pulling in a Go-side WIT parser
   (or shelling out to `wasm-tools`) would add a build-time dep without
   giving us anything more accurate. WIT's text format is just surface
   syntax — semantically identical `.wit` files can lex differently but
   compile to identical types, so working at the type-tree level avoids
   surface-level noise.

The upshot is that none of the three parts ships a hand-written file that
mirrors another's WIT:

| part        | release cadence | coupling                                              |
|-------------|-----------------|-------------------------------------------------------|
| Rust component | weekly       | self-contained (.wasm only)                           |
| Tengo runtime  | weekly | only knows generic WIT primitives + introspection |
| Go host        | rarely       | only knows generic WIT primitives + introspection     |

The Go host (`host/`) is **component-agnostic**: it knows how to load a WASI
p2 component, walk its WIT shape via wasmtime's component-type API, and call
functions whose args/results are restricted to `string` and resource handles.
It has zero built-in knowledge of `demo:tables/api`, `from-json`, or any
component-specific name.

The Tengo side is **also** component-agnostic. There's no hand-written
`tables.tengo` mirror file — the host walks the loaded component's WIT and
synthesizes a `c.exports` Tengo map at load time, so any WIT change in the
Rust component is picked up by re-running the script with the new `.wasm`,
no Tengo edit needed.

What's left to know on the script side is just the WIT vocabulary itself
(interface name, resource name, method names) — which is the necessary
contract you'd have to know anyway to talk to the component.

## Targeting `wasm32-wasip2`

The Rust component is built against `wasm32-wasip2`, which emits a real
component (not a core module needing `wasm-tools component new` to be wrapped
afterwards). The trade-off is that the Rust stdlib pulls in some WASI imports
even when the guest code itself doesn't use them — `wasi:cli/{stdin,stdout,
stderr,environment,exit,terminal-*}` and `wasi:io/{poll,error,streams}`.

The host satisfies all of those in two lines:

```c
wasmtime_component_linker_add_wasip2(linker);                 // wire the imports
wasmtime_context_set_wasi(ctx, inherited_stdio_config);       // give them a home
```

Both calls live in `host/wasmtime.go::LoadComponent`. `add_wasip2` was
introduced in wasmtime v41's C API; before that you'd have to either stub
each interface by hand or pin the guest to a target with no WASI imports
(e.g. `wasm32-unknown-unknown` + a manual component wrap). The shim is
type-tree-driven, so neither approach changes anything about how exports
are discovered or called — the WASI bit is purely about satisfying the
import side of the linker.

## Prerequisites

- Rust toolchain with the `wasm32-wasip2` target
  (`rustup target add wasm32-wasip2`)
- Go 1.24+ with cgo (`xcode-select --install` on macOS for the toolchain)
- `make`, `curl`, `tar`
- Optional, for inspecting the build:
  [`wasm-tools`](https://github.com/bytecodealliance/wasm-tools) — useful
  for `wasm-tools component wit <file>` and `wasm-tools print`.

## Build & run

```sh
make wasmtime    # one-time: downloads wasmtime v41 C API (~10MB) into host/third_party/
make run         # Go-direct demo
make tengo       # same scenario, driven from a Tengo script
```

Sample output (`make run`):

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

thread '<unnamed>' (1) panicked at src/lib.rs:62:9:
everything is on fire
note: run with `RUST_BACKTRACE=1` environment variable to display a backtrace
   trap: call: error while executing at wasm backtrace:
    0:   0xc6b9 - <unknown>!<wasm function 167>
    ...
   Caused by:
       wasm trap: wasm `unreachable` instruction executed
>> find-column({"name":"sample_id"})  [post-trap]
   call error: call: wasm trap: cannot enter component instance
drop: wasm trap: cannot enter component instance
```

`make tengo` produces the parallel output, prefixed with `find_column` /
`from_json` etc. (Tengo identifier convention).

### What guest panics look like

`always-panic` does `panic!("{}", message)`. Under the release profile's
`panic = "abort"` setting, Rust's panic compiles to LLVM `unreachable`,
which becomes the wasm `unreachable` instruction — i.e. a trap. On the host
side that surfaces as a non-NULL `wasmtime_error_t*` from
`wasmtime_component_func_call`, which we wrap into a Go error.

The panic *message* (`thread '<unnamed>' panicked at …`) gets printed to
the host's stderr because the host wires `wasi_config_inherit_stderr`
when setting up the WASI context. With a different routing (capture to a
buffer, drop, …) the wasm trap behaviour is the same; only the side
channel changes.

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

## The Tengo bridge

The host registers a single builtin module, `wasi`, exposing one function:

```tengo
wasi := import("wasi")
c    := wasi.load("./table_component.component.wasm")  // -> wasi-component | error
```

A `wasi-component` value supports:

```tengo
c.exports                            // auto-built map of the component's WIT
c.call(iface, name, args...)         // raw escape hatch (same plumbing)
c.close()
```

### Auto-discovery (`c.exports`)

When you index `c.exports`, the host walks the component's type tree via
`wasmtime_component_type_export_nth` + `wasmtime_component_instance_type_export_nth`
and builds a nested map:

```
c.exports
└── "demo:tables/api"            ← interface (canonical name; bracket access)
    └── table                     ← resource
        ├── from_json             ← [static]table.from-json
        ├── find_column           ← [method]table.find-column
        └── always_panic          ← [static]table.always-panic
```

Names are friendlied (kebab-case → snake_case) so dot access works on
identifier-like names; the canonical interface name (`demo:tables/api`,
contains `:` and `/`) still requires bracket access.

Each leaf is a Tengo callable that forwards its args (string or
`wasi-resource`) straight through to `Component.Call(iface, full_export_name, args)`.
Result lifting matches the Go-direct path:

  * `Ok` of `result<X, string>` unwraps to X.
  * `Err` and traps come back as Tengo `*Error`, so scripts use
    `is_error(...)` / `err.value`.
  * Resource handles round-trip as opaque `wasi-resource` values.

### Sample script

`component/tengo/demo.tengo` (full file in the repo):

```tengo
fmt  := import("fmt")
wasi := import("wasi")

c   := wasi.load(component_path)        // host injects this global
api := c.exports["demo:tables/api"]

table := api.table.from_json(`{"columns":[{"name":"a","type":"i32"}]}`)
col   := api.table.find_column(table, `{"name":"a"}`)
fmt.printf("col: %s\n", col)
```

The host injects `component_path` as a global so the script doesn't hardcode
the .wasm path. Sibling `.tengo` files in the entrypoint's directory are
auto-registered as importable source modules — useful if you want to add
helper modules later, but not required for this demo.

### Why this is genuinely decoupled

The whole Tengo side here — `wasi` builtin module, `c.exports` map,
auto-discovery — is implemented in `host/tengo.go` and `host/wasmtime.go`.
Nothing in the `component/` directory is required for a Tengo script to
talk to a different WASI p2 component. Drop in any `.wasm` whose exports
follow the canonical-ABI naming (`[static]X.foo`, `[method]X.foo`,
`[constructor]X`) and the script will see it under `c.exports` without
host or Tengo-side changes.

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
