# Internal import graph

This snapshot records direct imports between tracked sources at `bf1e0e3`.
The only additions since `82c63e7` are a callback test fixture and two imports
from existing test suites. Runtime relationships across processes
and languages appear in the [architecture map](architecture-governance.md#module-dependencies).
Enforced Go import directions are defined by the [architecture test](../architecture_test.go).

Go rows represent production packages. Their internal edges are identical on
macOS arm64, Linux amd64 and Windows amd64. JavaScript, TypeScript and Python
include tests and tooling. The JavaScript graph resolves workspace SDK exports,
type imports, re-exports and literal dynamic imports. The Python graph resolves
static module imports. Built artifacts, third-party packages and runtime-selected
plugin URLs fall outside these source graphs.

Source labels are repository-relative. Go targets use package paths relative
to the module root. JavaScript, TypeScript and Python targets use paths
relative to the importing file.

## Go packages

| Source | Direct internal imports |
| --- | --- |
| [module root](../) | `value` |
| [browser](../browser) | `.`, `host`, `internal/tsliteral`, `sqlite`, `value` |
| [call](../call) | `.` |
| [cmd/authorhost](../cmd/authorhost) | `.`, `browser`, `examples/authoring/browser`, `examples/document`, `host`, `internal/localfile`, `internal/workbenchhttp`, `sqlite` |
| [cmd/buildcheck](../cmd/buildcheck) | `examples/buildcheck`, `internal/boundedio` |
| [cmd/document](../cmd/document) | `.`, `examples/document`, `internal/localfile`, `internal/workbenchhttp` |
| [cmd/frame](../cmd/frame) | `.`, `contractgen`, `distribution`, `examples/authoring/native`, `internal/boundedio`, `internal/localfile`, `value` |
| [cmd/frame-runner](../cmd/frame-runner) | `process/runner` |
| [cmd/framedev](../cmd/framedev) | `.`, `browser`, `examples/authoring/browser`, `host`, `internal/boundedio`, `internal/localfile`, `internal/retirement`, `internal/workbenchhttp`, `process`, `process/runner`, `sqlite`, `value` |
| [contractgen](../contractgen) | `.`, `internal/boundedio`, `internal/localfile`, `internal/tsliteral`, `value` |
| [distribution](../distribution) | `.`, `host`, `internal/boundedio`, `internal/localfile`, `value` |
| [examples/authoring/browser](../examples/authoring/browser) | `browser`, `host`, `internal/localfile`, `value` |
| [examples/authoring/image](../examples/authoring/image) | `browser`, `examples/authoring/browser`, `host`, `internal/localfile` |
| [examples/authoring/importpolicy](../examples/authoring/importpolicy) | `.`, `examples/buildcheck`, `host`, `value` |
| [examples/authoring/native](../examples/authoring/native) | `.`, `examples/document`, `host`, `value` |
| [examples/authoring/remote](../examples/authoring/remote) | `.`, `host`, `process`, `remote`, `value` |
| [examples/authoring/remote/cmd](../examples/authoring/remote/cmd) | `examples/authoring/remote`, `internal/boundedio`, `remote`, `value` |
| [examples/buildcheck](../examples/buildcheck) | `.`, `host`, `value` |
| [examples/document](../examples/document) | `.`, `browser`, `distribution`, `host`, `internal/boundedio`, `internal/localfile`, `internal/retirement`, `sqlite`, `value` |
| [examples/document-indexer](../examples/document-indexer) | `.`, `host`, `process`, `process/runner`, `sqlite`, `value` |
| [host](../host) | `.`, `value` |
| [internal/boundedio](../internal/boundedio) | — |
| [internal/localfile](../internal/localfile) | `internal/boundedio` |
| [internal/retirement](../internal/retirement) | `.`, `host`, `sqlite`, `value` |
| [internal/tsliteral](../internal/tsliteral) | — |
| [internal/workbenchhttp](../internal/workbenchhttp) | — |
| [process](../process) | `.`, `distribution`, `host`, `process/runner`, `sqlite`, `value` |
| [process/mcp](../process/mcp) | `.`, `distribution`, `host`, `process`, `value` |
| [process/runner](../process/runner) | `.`, `internal/boundedio`, `internal/localfile`, `value` |
| [remote](../remote) | `.`, `distribution`, `host`, `process`, `value` |
| [scripts](../scripts) | `.`, `browser`, `internal/localfile`, `process`, `value` |
| [sqlite](../sqlite) | `.`, `host`, `internal/localfile`, `value` |
| [value](../value) | — |
| [wasm](../wasm) | `.`, `distribution`, `host`, `value` |

## SDK sources and tests

| Source | Direct internal imports |
| --- | --- |
| [sdk/src/acquisition.test.ts](../sdk/src/acquisition.test.ts) | `./errors.ts`, `./lifetime.ts` |
| [sdk/src/browser/channel-recovery.test.ts](../sdk/src/browser/channel-recovery.test.ts) | `./http.ts`, `./pump.ts`, `./runtime.ts`, `../index.ts`, `../protocol.generated.ts` |
| [sdk/src/browser/control.test.ts](../sdk/src/browser/control.test.ts) | `./control.ts`, `../errors.ts` |
| [sdk/src/browser/control.ts](../sdk/src/browser/control.ts) | `../errors.ts`, `../promise-observation.ts`, `../protocol-capture.ts`, `../protocol.generated.ts` |
| [sdk/src/browser/decision.test.ts](../sdk/src/browser/decision.test.ts) | `./runtime.test.fixture.ts`, `../index.ts`, `../protocol.generated.ts` |
| [sdk/src/browser/execution.ts](../sdk/src/browser/execution.ts) | `./control.ts`, `./identity.ts`, `./outbox.ts`, `./preparation.ts`, `../index.ts`, `../json.ts`, `../protocol-capture.ts`, `../protocol.generated.ts` |
| [sdk/src/browser/http.test.ts](../sdk/src/browser/http.test.ts) | `./http.ts`, `./response.ts`, `../index.ts`, `../protocol.generated.ts` |
| [sdk/src/browser/http.ts](../sdk/src/browser/http.ts) | `./control.ts`, `./response.ts`, `./trust.ts`, `../index.ts`, `../json.ts`, `../protocol.generated.ts` |
| [sdk/src/browser/http_validation.test.ts](../sdk/src/browser/http_validation.test.ts) | `./http.ts`, `../index.ts`, `../protocol.generated.ts` |
| [sdk/src/browser/identity.test.ts](../sdk/src/browser/identity.test.ts) | `./identity.ts` |
| [sdk/src/browser/identity.ts](../sdk/src/browser/identity.ts) | `../contracts.ts`, `../protocol.generated.ts` |
| [sdk/src/browser/import.test.ts](../sdk/src/browser/import.test.ts) | `./runtime.test.fixture.ts`, `./runtime.ts`, `../index.ts`, `../protocol.generated.ts` |
| [sdk/src/browser/index.ts](../sdk/src/browser/index.ts) | `./control.ts`, `./execution.ts`, `./http.ts`, `./modules.ts`, `./publication.ts`, `./pump.ts`, `./response.ts`, `./runtime.ts`, `./selection.ts`, `./use.ts` |
| [sdk/src/browser/modules.test.ts](../sdk/src/browser/modules.test.ts) | `./modules.ts`, `../index.ts`, `../protocol.generated.ts` |
| [sdk/src/browser/modules.ts](../sdk/src/browser/modules.ts) | `./identity.ts`, `../index.ts`, `../promise-observation.ts`, `../protocol.generated.ts` |
| [sdk/src/browser/outbox.test.ts](../sdk/src/browser/outbox.test.ts) | `./control.ts`, `./outbox.ts`, `../protocol.generated.ts` |
| [sdk/src/browser/outbox.ts](../sdk/src/browser/outbox.ts) | `./control.ts`, `./identity.ts`, `../index.ts`, `../json.ts`, `../protocol-capture.ts`, `../protocol.generated.ts` |
| [sdk/src/browser/preparation.ts](../sdk/src/browser/preparation.ts) | `./control.ts`, `./identity.ts`, `../index.ts`, `../promise-observation.ts`, `../protocol-capture.ts`, `../protocol.generated.ts` |
| [sdk/src/browser/publication.test.ts](../sdk/src/browser/publication.test.ts) | `./publication.ts`, `../protocol.generated.ts` |
| [sdk/src/browser/publication.ts](../sdk/src/browser/publication.ts) | `./control.ts`, `./execution.ts`, `./identity.ts`, `./outbox.ts`, `../contracts.ts`, `../errors.ts`, `../json.ts`, `../lifetime.ts`, `../protocol-capture.ts`, `../protocol.generated.ts` |
| [sdk/src/browser/pump.test.ts](../sdk/src/browser/pump.test.ts) | `./control.ts`, `./pump.ts`, `./runtime.ts`, `../callback-observation.test.fixture.ts`, `../index.ts`, `../protocol.generated.ts` |
| [sdk/src/browser/pump.ts](../sdk/src/browser/pump.ts) | `./runtime.ts`, `../callback-observation.ts`, `../index.ts` |
| [sdk/src/browser/response.ts](../sdk/src/browser/response.ts) | — |
| [sdk/src/browser/runtime.test.fixture.ts](../sdk/src/browser/runtime.test.fixture.ts) | `./control.ts`, `./runtime.ts`, `../index.ts`, `../protocol.generated.ts` |
| [sdk/src/browser/runtime.test.ts](../sdk/src/browser/runtime.test.ts) | `./control.ts`, `./http.ts`, `./runtime.test.fixture.ts`, `./runtime.ts`, `../index.ts`, `../protocol.generated.ts` |
| [sdk/src/browser/runtime.ts](../sdk/src/browser/runtime.ts) | `./control.ts`, `./execution.ts`, `./identity.ts`, `./outbox.ts`, `./publication.ts`, `./use.ts`, `../index.ts`, `../json.ts`, `../promise-observation.ts`, `../protocol-capture.ts`, `../protocol.generated.ts` |
| [sdk/src/browser/selection.test.ts](../sdk/src/browser/selection.test.ts) | `./selection.ts`, `../contracts.ts`, `../protocol.generated.ts` |
| [sdk/src/browser/selection.ts](../sdk/src/browser/selection.ts) | `../index.ts`, `../json.ts`, `../protocol-capture.ts`, `../protocol.generated.ts` |
| [sdk/src/browser/trust.test.ts](../sdk/src/browser/trust.test.ts) | `./trust.ts` |
| [sdk/src/browser/trust.ts](../sdk/src/browser/trust.ts) | — |
| [sdk/src/browser/use.ts](../sdk/src/browser/use.ts) | `./control.ts`, `./execution.ts`, `./identity.ts`, `../index.ts`, `../json.ts`, `../protocol.generated.ts` |
| [sdk/src/callback-observation.test.fixture.ts](../sdk/src/callback-observation.test.fixture.ts) | — |
| [sdk/src/callback-observation.ts](../sdk/src/callback-observation.ts) | — |
| [sdk/src/contracts.test.ts](../sdk/src/contracts.test.ts) | `./contracts.ts`, `./index.ts`, `./protocol.generated.ts`, `./unit.ts` |
| [sdk/src/contracts.ts](../sdk/src/contracts.ts) | `./errors.ts`, `./identity.ts`, `./protocol.generated.ts` |
| [sdk/src/errors.ts](../sdk/src/errors.ts) | `./protocol.generated.ts` |
| [sdk/src/identity.ts](../sdk/src/identity.ts) | `./protocol.generated.ts` |
| [sdk/src/index.ts](../sdk/src/index.ts) | `./contracts.ts`, `./errors.ts`, `./identity.ts`, `./lifetime.ts`, `./unit.ts` |
| [sdk/src/json.test.ts](../sdk/src/json.test.ts) | `./json.ts` |
| [sdk/src/json.ts](../sdk/src/json.ts) | — |
| [sdk/src/lifetime.test.ts](../sdk/src/lifetime.test.ts) | `./lifetime.ts` |
| [sdk/src/lifetime.ts](../sdk/src/lifetime.ts) | `./callback-observation.ts`, `./errors.ts`, `./protocol.generated.ts` |
| [sdk/src/lifetime_failure.test.ts](../sdk/src/lifetime_failure.test.ts) | `./callback-observation.test.fixture.ts`, `./errors.ts`, `./lifetime.ts` |
| [sdk/src/node/activation.test.ts](../sdk/src/node/activation.test.ts) | `../lifetime.ts`, `./contract.ts`, `./index.ts`, `./peer.ts` |
| [sdk/src/node/contract.test.ts](../sdk/src/node/contract.test.ts) | `../json.ts`, `./contract.ts` |
| [sdk/src/node/contract.ts](../sdk/src/node/contract.ts) | `../identity.ts`, `../index.ts`, `../json.ts`, `./limits.ts`, `./schema.ts` |
| [sdk/src/node/format.ts](../sdk/src/node/format.ts) | — |
| [sdk/src/node/index.test.ts](../sdk/src/node/index.test.ts) | `./contract.ts`, `./index.ts`, `./limits.ts`, `./peer.ts` |
| [sdk/src/node/index.ts](../sdk/src/node/index.ts) | `./contract.ts`, `./peer.ts`, `./serve.ts`, `./unit.ts` |
| [sdk/src/node/instance.ts](../sdk/src/node/instance.ts) | `../identity.ts`, `../lifetime.ts`, `./contract.ts`, `./peer.ts`, `./stream.ts`, `./unit.ts`, `../protocol.generated.ts` |
| [sdk/src/node/limits.test.ts](../sdk/src/node/limits.test.ts) | `../json.ts`, `./contract.ts`, `./limits.ts`, `./schema.ts` |
| [sdk/src/node/limits.ts](../sdk/src/node/limits.ts) | `../json.ts` |
| [sdk/src/node/pattern.ts](../sdk/src/node/pattern.ts) | `./limits.ts` |
| [sdk/src/node/payload_capture.test.ts](../sdk/src/node/payload_capture.test.ts) | `./contract.ts`, `./index.ts`, `./peer.ts` |
| [sdk/src/node/peer.test.ts](../sdk/src/node/peer.test.ts) | `./peer.ts` |
| [sdk/src/node/peer.ts](../sdk/src/node/peer.ts) | `../json.ts`, `./contract.ts` |
| [sdk/src/node/profile.test.ts](../sdk/src/node/profile.test.ts) | `../json.ts`, `./contract.ts`, `./schema.ts` |
| [sdk/src/node/schema.ts](../sdk/src/node/schema.ts) | `../json.ts`, `./format.ts`, `./limits.ts`, `./pattern.ts` |
| [sdk/src/node/schema_capture.test.ts](../sdk/src/node/schema_capture.test.ts) | `../json.ts`, `./contract.ts`, `./limits.ts`, `./schema.ts` |
| [sdk/src/node/schema_reference.test.ts](../sdk/src/node/schema_reference.test.ts) | `./contract.ts`, `./schema.ts` |
| [sdk/src/node/serve.ts](../sdk/src/node/serve.ts) | `../lifetime.ts`, `./instance.ts`, `./peer.ts`, `./unit.ts` |
| [sdk/src/node/sparse_json.test.ts](../sdk/src/node/sparse_json.test.ts) | `../json.ts`, `./limits.ts`, `./schema.ts` |
| [sdk/src/node/stream.ts](../sdk/src/node/stream.ts) | `../index.ts`, `./peer.ts` |
| [sdk/src/node/unit.ts](../sdk/src/node/unit.ts) | `../identity.ts`, `../index.ts`, `./contract.ts` |
| [sdk/src/promise-observation.test.ts](../sdk/src/promise-observation.test.ts) | `./promise-observation.ts` |
| [sdk/src/promise-observation.ts](../sdk/src/promise-observation.ts) | — |
| [sdk/src/protocol-capture.ts](../sdk/src/protocol-capture.ts) | `./json.ts`, `./protocol.generated.ts` |
| [sdk/src/protocol.generated.ts](../sdk/src/protocol.generated.ts) | — |
| [sdk/src/protocol.test.ts](../sdk/src/protocol.test.ts) | `./protocol.generated.ts` |
| [sdk/src/react/index.test.tsx](../sdk/src/react/index.test.tsx) | `../browser/index.ts`, `../index.ts`, `../protocol.generated.ts`, `./index.ts` |
| [sdk/src/react/index.ts](../sdk/src/react/index.ts) | `../browser/index.ts`, `../index.ts`, `../protocol-capture.ts`, `../protocol.generated.ts` |
| [sdk/src/unit.test.ts](../sdk/src/unit.test.ts) | `./contracts.ts`, `./lifetime.ts`, `./unit.ts` |
| [sdk/src/unit.ts](../sdk/src/unit.ts) | `./contracts.ts`, `./identity.ts`, `./lifetime.ts` |

## JavaScript and TypeScript examples

| Source | Direct internal imports |
| --- | --- |
| [examples/authoring/browser/build.mjs](../examples/authoring/browser/build.mjs) | — |
| [examples/authoring/browser/client.test.mjs](../examples/authoring/browser/client.test.mjs) | `./src/contracts.generated.ts`, `../../../sdk/src/protocol.generated.ts` |
| [examples/authoring/browser/failures.test.mjs](../examples/authoring/browser/failures.test.mjs) | `./src/author/failures.ts` |
| [examples/authoring/browser/src/author/connection.ts](../examples/authoring/browser/src/author/connection.ts) | `./failures.ts`, `./query-task.ts`, `../contracts.generated.ts`, `../../../../../sdk/src/browser/index.ts`, `../../../../../sdk/src/index.ts`, `../../../../../sdk/src/json.ts`, `../../../../../sdk/src/protocol.generated.ts` |
| [examples/authoring/browser/src/author/failures.ts](../examples/authoring/browser/src/author/failures.ts) | — |
| [examples/authoring/browser/src/author/query-task.ts](../examples/authoring/browser/src/author/query-task.ts) | `../../../../../sdk/src/browser/index.ts`, `../../../../../sdk/src/index.ts`, `../../../../../sdk/src/protocol.generated.ts` |
| [examples/authoring/browser/src/client.ts](../examples/authoring/browser/src/client.ts) | `./author/connection.ts`, `./contracts.generated.ts`, `./contracts.ts`, `./conversion.ts`, `../../../../sdk/src/browser/index.ts` |
| [examples/authoring/browser/src/contracts.generated.ts](../examples/authoring/browser/src/contracts.generated.ts) | `../../../../sdk/src/json.ts` |
| [examples/authoring/browser/src/contracts.ts](../examples/authoring/browser/src/contracts.ts) | `./contracts.generated.ts`, `../../../../sdk/src/index.ts` |
| [examples/authoring/browser/src/conversion.ts](../examples/authoring/browser/src/conversion.ts) | `./author/query-task.ts`, `./contracts.generated.ts`, `./contracts.ts`, `../../../../sdk/src/browser/index.ts`, `../../../../sdk/src/index.ts`, `../../../../sdk/src/json.ts`, `../../../../sdk/src/protocol.generated.ts` |
| [examples/authoring/browser/src/plugins.ts](../examples/authoring/browser/src/plugins.ts) | `./contracts.generated.ts`, `./contracts.ts`, `../../../../sdk/src/browser/index.ts`, `../../../../sdk/src/index.ts` |
| [examples/authoring/browser/workflow.test.mjs](../examples/authoring/browser/workflow.test.mjs) | — |
| [examples/authoring/development/chromium.mjs](../examples/authoring/development/chromium.mjs) | — |
| [examples/authoring/development/contracts.generated.ts](../examples/authoring/development/contracts.generated.ts) | `../../../sdk/src/json.ts` |
| [examples/authoring/development/fixtures.mjs](../examples/authoring/development/fixtures.mjs) | — |
| [examples/authoring/development/process.test.mjs](../examples/authoring/development/process.test.mjs) | `./fixtures.mjs` |
| [examples/authoring/development/process/worker.mjs](../examples/authoring/development/process/worker.mjs) | `../../../../sdk/src/node/index.ts` |
| [examples/authoring/development/project.mjs](../examples/authoring/development/project.mjs) | — |
| [examples/authoring/development/realm.mjs](../examples/authoring/development/realm.mjs) | `./chromium.mjs`, `./contracts.generated.ts` |
| [examples/authoring/development/workflow.test.mjs](../examples/authoring/development/workflow.test.mjs) | `./fixtures.mjs`, `./project.mjs` |
| [examples/authoring/image/src/client.ts](../examples/authoring/image/src/client.ts) | `./contracts.generated.ts`, `./contracts.ts`, `../../../../sdk/src/browser/index.ts` |
| [examples/authoring/image/src/contracts.generated.ts](../examples/authoring/image/src/contracts.generated.ts) | `../../../../sdk/src/json.ts` |
| [examples/authoring/image/src/contracts.ts](../examples/authoring/image/src/contracts.ts) | `./contracts.generated.ts`, `../../../../sdk/src/index.ts` |
| [examples/authoring/image/src/plugins.ts](../examples/authoring/image/src/plugins.ts) | `./contracts.ts`, `../../../../sdk/src/index.ts` |
| [examples/document-indexer/index.mjs](../examples/document-indexer/index.mjs) | `../../sdk/src/node/index.ts` |
| [examples/document/assets/preview.js](../examples/document/assets/preview.js) | — |
| [examples/document/web/browser.test.mjs](../examples/document/web/browser.test.mjs) | — |
| [examples/document/web/connection.test.mjs](../examples/document/web/connection.test.mjs) | `./task-fixture.mjs` |
| [examples/document/web/control-lifetime.test.mjs](../examples/document/web/control-lifetime.test.mjs) | `./src/document-server.ts`, `./src/preview-session.ts`, `../../../sdk/src/index.ts`, `../../../sdk/src/json.ts` |
| [examples/document/web/server.test.mjs](../examples/document/web/server.test.mjs) | `./src/document-server.ts`, `./task-fixture.mjs`, `../../../sdk/src/index.ts` |
| [examples/document/web/src/api.generated.ts](../examples/document/web/src/api.generated.ts) | `../../../../sdk/src/json.ts` |
| [examples/document/web/src/converter-update.ts](../examples/document/web/src/converter-update.ts) | `./api.generated.ts` |
| [examples/document/web/src/document-server.ts](../examples/document/web/src/document-server.ts) | `./api.generated.ts`, `../../../../sdk/src/browser/index.ts`, `../../../../sdk/src/index.ts`, `../../../../sdk/src/json.ts` |
| [examples/document/web/src/main.ts](../examples/document/web/src/main.ts) | `./api.generated.ts`, `./converter-update.ts`, `./document-server.ts`, `./preview-connection.ts`, `../../../../sdk/src/index.ts` |
| [examples/document/web/src/preview-connection.ts](../examples/document/web/src/preview-connection.ts) | `./api.generated.ts`, `./document-server.ts`, `./preview-session.ts`, `./serial-actions.ts`, `../../../../sdk/src/index.ts` |
| [examples/document/web/src/preview-session.ts](../examples/document/web/src/preview-session.ts) | `./api.generated.ts`, `./document-server.ts`, `./serial-actions.ts`, `../../../../sdk/src/browser/index.ts`, `../../../../sdk/src/index.ts`, `../../../../sdk/src/json.ts`, `../../../../sdk/src/protocol.generated.ts` |
| [examples/document/web/src/serial-actions.ts](../examples/document/web/src/serial-actions.ts) | `../../../../sdk/src/index.ts` |
| [examples/document/web/task-fixture.mjs](../examples/document/web/task-fixture.mjs) | — |
| [examples/document/web/vite.config.ts](../examples/document/web/vite.config.ts) | — |
| [examples/document/web/workflow.test.mjs](../examples/document/web/workflow.test.mjs) | `./task-fixture.mjs` |

## JavaScript and TypeScript conformance and tooling

| Source | Direct internal imports |
| --- | --- |
| [conformance/duplex/worker.mjs](../conformance/duplex/worker.mjs) | `../../sdk/src/node/index.ts` |
| [scripts/check-pack.mjs](../scripts/check-pack.mjs) | — |
| [scripts/check-pack.test.mjs](../scripts/check-pack.test.mjs) | — |
| [scripts/pack-consumer/full.mts](../scripts/pack-consumer/full.mts) | `../../sdk/src/json.ts`, `../../sdk/src/node/index.ts`, `../../sdk/src/react/index.ts` |
| [scripts/pack-consumer/minimal.mts](../scripts/pack-consumer/minimal.mts) | `../../sdk/src/browser/index.ts`, `../../sdk/src/index.ts`, `../../sdk/src/json.ts`, `../../sdk/src/lifetime.ts`, `../../sdk/src/protocol.generated.ts` |
| [scripts/prepare-sdk.mjs](../scripts/prepare-sdk.mjs) | — |

## Python modules, examples, tests and tooling

| Source | Direct internal imports |
| --- | --- |
| [examples/authoring/development/process/worker.py](../examples/authoring/development/process/worker.py) | `../../../../python/frame/src/frame_sdk/__init__.py` |
| [examples/authoring/python/plugin.py](../examples/authoring/python/plugin.py) | `../../../python/frame/src/frame_sdk/__init__.py` |
| [python/frame/src/frame_sdk/__init__.py](../python/frame/src/frame_sdk/__init__.py) | `./_peer.py`, `./_version.py`, `./contract.py`, `./json.py`, `./lifetime.py`, `./process.py`, `./schema.py` |
| [python/frame/src/frame_sdk/_peer.py](../python/frame/src/frame_sdk/_peer.py) | `./_profile.py`, `./json.py` |
| [python/frame/src/frame_sdk/_predicates.py](../python/frame/src/frame_sdk/_predicates.py) | `./_profile.py` |
| [python/frame/src/frame_sdk/_profile.py](../python/frame/src/frame_sdk/_profile.py) | — |
| [python/frame/src/frame_sdk/_stream.py](../python/frame/src/frame_sdk/_stream.py) | `./_peer.py`, `./_profile.py` |
| [python/frame/src/frame_sdk/_version.py](../python/frame/src/frame_sdk/_version.py) | — |
| [python/frame/src/frame_sdk/contract.py](../python/frame/src/frame_sdk/contract.py) | `./_profile.py`, `./json.py`, `./schema.py` |
| [python/frame/src/frame_sdk/json.py](../python/frame/src/frame_sdk/json.py) | `./_profile.py` |
| [python/frame/src/frame_sdk/lifetime.py](../python/frame/src/frame_sdk/lifetime.py) | — |
| [python/frame/src/frame_sdk/process.py](../python/frame/src/frame_sdk/process.py) | `./_peer.py`, `./_profile.py`, `./_stream.py`, `./contract.py`, `./json.py`, `./lifetime.py` |
| [python/frame/src/frame_sdk/schema.py](../python/frame/src/frame_sdk/schema.py) | `./_predicates.py`, `./_profile.py`, `./json.py` |
| [python/frame/tests/relay_worker.py](../python/frame/tests/relay_worker.py) | `../src/frame_sdk/__init__.py`, `../src/frame_sdk/_profile.py` |
| [python/frame/tests/test_process.py](../python/frame/tests/test_process.py) | `../src/frame_sdk/__init__.py`, `../src/frame_sdk/_peer.py`, `../src/frame_sdk/_profile.py`, `../src/frame_sdk/process.py` |
| [python/frame/tests/test_profile.py](../python/frame/tests/test_profile.py) | `../src/frame_sdk/__init__.py`, `../src/frame_sdk/_profile.py` |
| [python/frame/tests/test_stream.py](../python/frame/tests/test_stream.py) | `../src/frame_sdk/__init__.py`, `../src/frame_sdk/_peer.py`, `../src/frame_sdk/_profile.py`, `../src/frame_sdk/process.py`, `./relay_worker.py` |
| [python/frame/tests/worker.py](../python/frame/tests/worker.py) | `../src/frame_sdk/__init__.py`, `../src/frame_sdk/_profile.py` |
| [scripts/check-published.py](../scripts/check-published.py) | — |
| [scripts/check-python-sdk.py](../scripts/check-python-sdk.py) | — |
| [scripts/go-consumer.py](../scripts/go-consumer.py) | — |
| [scripts/go-consumer.test.py](../scripts/go-consumer.test.py) | — |
