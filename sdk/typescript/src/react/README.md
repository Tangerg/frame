# React component lifetime

A component calls `useLifetime()` from `@frame/sdk/react` to acquire resources
and start work under its current mount. The hook requires React 19 and throws
a `FrameError` with code `invalid` outside a lifetime provider.

An embedding application can supply `<LifetimeProvider value={owner}>` in its
own React tree. The Frame host adapter in `@frame/runtime/react` supplies the
provider automatically and closes the mount's child lifetime on unmount.
