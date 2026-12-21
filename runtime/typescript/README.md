# Frame TypeScript runtime

Install this package in the application that runs a browser Realm. Plugin modules
declare their contracts and units with `@frame/sdk`. The runtime takes the matching
SDK as a peer so declarations, lifetimes and React context share a single instance.

Download both archives from the same [release](https://github.com/Tangerg/frame/releases/latest).

```sh
npm install ./frame-sdk-<version>.tgz ./frame-runtime-<version>.tgz
```

| Import | Host responsibility |
| --- | --- |
| [`@frame/runtime/browser`](src/browser/README.md) | Connect the Realm, load approved modules, select contributions and deliver release proofs. |
| `@frame/runtime/browser/author` | Connect a development client to its author Host and run its queries. |
| `@frame/runtime/protocol` | Decode control messages generated from the Go browser bridge. Shared contract and release types come from `@frame/sdk`. |
| [`@frame/runtime/react`](src/react/README.md) | Bind an approved component and own a React DOM root. |

The browser entries work without React. Mounting requires React and React DOM 19
and their type packages for TypeScript.

## Migrating a host

Move `connectRealm`, `select`, `isControlRefusal` and session types to
`@frame/runtime/browser`. Import `connectAuthor` and `Query` from
`@frame/runtime/browser/author`. Catch `RealmError` for control failures.
A local SDK `FrameError` carries no evidence about a dispatched operation.
Keep `readResponseBytes` in `@frame/sdk/browser`, `useLifetime` in
`@frame/sdk/react` and shared types such as `ContractRef` in `@frame/sdk`.
