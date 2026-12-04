# Isolated WebAssembly guests

Frame supports a pure transform ABI and a WASI Preview 1 command ABI through
the same wazero interpreter. Both run one portable unary query per guest.
Register the requested driver with the Host that owns the contract and use
the same distribution Store for archive installation and preparation.
For either profile, the driver instantiates and closes an anonymous guest before
the Host publishes the service. Imports must link and the initial data must fit
in memory. Guest entry points run only when a caller invokes the query.

## Pure transform

`wasm.New` registers the `wasm-transform` profile.
Publisher policy, installation, the exact binding and Use remain with their
original owners.

An archive unit declares one module entry and one portable service export. Its
contract declares one unary query. The guest is a WebAssembly core module with
no imports, tables or start section. There is no WASI or host function registry.
Guest code has no file, environment, network or process API through this driver.

| Export | ABI |
| --- | --- |
| `memory` | The guest's linear memory |
| `alloc` | `(i32 byteCount) -> i32 inputOffset` |
| `transform` | `(i32 inputOffset, i32 byteCount) -> i64 outputSpan` |

The driver checks the input byte limit before validating the input contract.
The caller writes the admitted JSON bytes into the allocated range. The result
packs the output offset into the upper 32 bits and the byte count into the lower
32 bits. Frame validates the bounded returned JSON against the output contract.

## WASI command

`wasm.NewWASI` registers `wasm-wasi-command`. An archive unit declares one core
module and one portable service export with a unary query. Compile the command
for WASI Preview 1. For example, a Go author builds it with:

```sh
GOOS=wasip1 GOARCH=wasm go build -o command.wasm ./cmd/normalize
```

Preparation links the module against the installed WASI Preview 1 functions.
An incompatible import fails acquisition before the Host exposes the service.
For each query, `_start` reads one JSON value from stdin. An exit with status
zero must produce one JSON value on stdout. The driver validates that
value against the method's output schema. The original nonzero exit remains
available as a wazero `sys.ExitError`, including when stdout also exceeds its budget.

The command receives only its input over stdin, bounded stdout and discarded
stderr. Its WASI environment contains no host arguments or environment,
preopened directories, sockets or custom host functions. The runtime uses
its default virtual clocks and random source. A module can declare one fixed
function table within the configured `WASILimits.TableElements` budget. The
engine disallows table growth and the driver rejects guest start sections.

## Budgets and release

The Host supplies positive limits for module bytes, per-invocation linear
memory pages, input and output JSON bytes, and elapsed guest-call time. Every
call instantiates fresh memory and globals. Wazero interrupts execution when the
call context expires. The borrow joins the original engine call and closes the
guest before release. The Host instance owns the compiled module and runtime.

Module loading and interpreter bookkeeping run inside the Host process. The
memory limit covers guest linear memory, and the call timeout covers guest
execution. OS-level memory, aggregate CPU budgets, and isolation from engine
defects require an additional process boundary in public multi-tenant deployments.

`go test -race ./sdk/go/wasm` installs and executes the archives through the public
Host path. The fixtures in `testdata/` include a Go WASI command and small
WAT modules for transform behavior and WASI import linking. The suite checks
file, environment and network access alongside timeout, memory, function table
and JSON limits. Rebuild a changed WAT fixture with
`wat2wasm testdata/<name>.wat -o testdata/<name>.wasm` from this directory.
