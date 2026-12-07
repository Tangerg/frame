# Isolated WebAssembly guests

Frame supports a pure transform ABI and a WASI Preview 1 command ABI on the same
wazero interpreter, each running one portable unary query per guest. Register the
driver with the Host that owns the contract and the same distribution Store used
for installation. Preparation instantiates and closes an anonymous guest, so
imports must link and initial data must fit before the service is published;
entry points run only when the query is invoked.

## Pure transform

`wasm.New` registers `wasm-transform`. A unit declares one module entry and one
portable service export with a unary query. The guest is a core module with no
imports, tables or start section, so it has no file, environment, network or
process API.

| Export | ABI |
| --- | --- |
| `memory` | The guest's linear memory |
| `alloc` | `(i32 byteCount) -> i32 inputOffset` |
| `transform` | `(i32 inputOffset, i32 byteCount) -> i64 outputSpan` |

The input byte limit is checked before contract validation and the admitted JSON
is written into the allocated range. The result packs the output offset in the
upper 32 bits and the length in the lower 32; the bounded output is validated
against the contract.

## WASI command

`wasm.NewWASI` registers `wasm-wasi-command` for a WASI Preview 1 core module
with one unary query export, for example:

```sh
GOOS=wasip1 GOARCH=wasm go build -o command.wasm ./cmd/normalize
```

Preparation links the module against WASI Preview 1; an incompatible import fails
acquisition. Each query runs `_start` with one JSON value on stdin, and a zero
exit must write one JSON value to stdout, validated against the output schema. A
nonzero exit stays available as a wazero `sys.ExitError`. The guest gets only
stdin, bounded stdout and discarded stderr: no arguments, environment,
preopens, sockets or host functions, with default virtual clocks and randomness.
One fixed function table within `WASILimits.TableElements` is allowed; tables
cannot grow and start sections are refused.

## Budgets and release

The Host supplies positive limits for module bytes, linear memory pages per call,
input and output bytes and guest-call time. Every call gets fresh memory and
globals, wazero interrupts it when the context expires, and the borrow joins the
engine call and closes the guest before release. Loading and interpreter
bookkeeping run in the Host process: OS memory, aggregate CPU and isolation from
engine defects need a process boundary in multi-tenant deployments.

`go test -race ./sdk/go/wasm` installs and runs the `testdata/` archives (a Go
WASI command and WAT modules) through the public Host path. Rebuild a changed WAT
fixture with `wat2wasm testdata/<name>.wat -o testdata/<name>.wasm`.
