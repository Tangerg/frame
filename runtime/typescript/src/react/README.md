# React components of units

`@frame/runtime/react` mounts a React component that a unit in the same page
provides:

```ts
import { bindComponent, mount } from "@frame/runtime/react";

const preview = bindComponent(use, use.objects[0], contracts.preview);
const left = await mount(preview, { container: leftPane, props });
const right = await mount(preview, { container: rightPane, props });
await right.render(updatedProps);
await left.close();
```

Each mount has its own React root and its own lifetime. The component reads that
lifetime with `useLifetime()` from `@frame/sdk/react`. `close` unmounts the
component and waits for the work and the cleanups of its lifetime. Closing the Use
closes all its mounts.

`mount` and `render` hand the props to React and do not wait until the page shows
them. An error that the component does not catch closes the mount and goes to
`onError`, or else to `reportError`. To put providers of the application around the
component, pass `wrap`.
