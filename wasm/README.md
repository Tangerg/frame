# Wasm transform

The `wasm-transform` driver runs pure WebAssembly queries in a dedicated
wazero interpreter. Register the driver with the Host that owns the contract
and use the same distribution Store for archive installation and preparation.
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

The Host supplies positive limits for module bytes, per-invocation linear
memory pages, input and output JSON bytes, and elapsed guest-call time. Every
call instantiates fresh memory and globals. Wazero interrupts execution when the
call context expires. The borrow joins the original engine call and closes the
guest before release. The Host instance owns the compiled module and runtime.

Module loading and interpreter bookkeeping run inside the Host process. The
memory limit covers guest linear memory, and the call timeout covers guest
execution. OS-level memory, aggregate CPU budgets, and isolation from engine
defects require an additional process boundary in public multi-tenant deployments.

The WAT fixtures in `testdata` can be assembled with WABT's `wat2wasm`.
`go test -race ./wasm` installs their archives through the public Host path.
