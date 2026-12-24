# WebAssembly

Package `wasm` runs units as WebAssembly guests inside the Host process. A unit
has one module and exports one portable service with one unary query. It has no
imports. Every call runs in a new guest with its own memory.

Register the driver with the Host. It needs the distribution Store that holds the
installed release.

| Driver | Profile | Guest |
| --- | --- | --- |
| `New` | `wasm-transform` | A core module that only transforms its own memory. |
| `NewWASI` | `wasm-wasi-command` | A WASI Preview 1 command. |

A guest has no access to files, the network, the environment, arguments or host
functions. Preparation refuses a module that needs more than its profile provides
or has a start section.

## Transform

The module has no imports and no tables. It exports:

| Export | Type |
| --- | --- |
| `memory` | The linear memory |
| `alloc` | `(i32 byteCount) -> i32 inputOffset` |
| `transform` | `(i32 inputOffset, i32 byteCount) -> i64` with the output offset in the upper and its length in the lower 32 bits |

Input and output are JSON.

## WASI command

```sh
GOOS=wasip1 GOARCH=wasm go build -o command.wasm ./cmd/normalize
```

Each call runs `_start` with the JSON input on standard input. A command that
succeeds exits with zero and has written one JSON value to standard output. Any
other exit code is a `sys.ExitError` of wazero. Standard error goes to the file
given to `NewWASI`. The clock and the random numbers are deterministic, so a guest
cannot make secrets. The module can have one function table of at most
`WASILimits.TableElements`.

## Limits

`Limits` bounds the module, the memory pages, the input, the output and the time
of a call. A call that is too slow is interrupted. The interpreter itself runs in
the Host process. To limit its memory and CPU, or to contain a defect in it, run
the Host in a process of its own.
