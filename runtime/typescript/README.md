# Frame TypeScript runtime

`@frame/runtime` is for an application whose pages run browser units. A plugin
module needs only `@frame/sdk`.

Download both archives from the same
[release](https://github.com/Tangerg/frame/releases/latest):

```sh
npm install ./frame-sdk-<version>.tgz ./frame-runtime-<version>.tgz
```

The SDK is a peer dependency: the application and its plugin modules must share
one copy of it.

| Import | Purpose |
| --- | --- |
| [`@frame/runtime/browser`](src/browser/README.md) | Connect a page to its Host and use what the Host approved. |
| [`@frame/runtime/browser/author`](src/browser/README.md#author-projects) | The same for the page of an author project. |
| [`@frame/runtime/react`](src/react/README.md) | Mount React components that units provide. |
| `@frame/runtime/protocol` | Types and decoders of the control messages. |

Only `@frame/runtime/react` needs React and React DOM 19. A TypeScript project
also needs their type packages.
