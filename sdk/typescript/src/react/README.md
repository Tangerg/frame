# React lifetimes

`@frame/sdk/react` gives a React component the lifetime of its mount. It needs
React 19.

`useLifetime()` returns the `Lifetime` of the nearest `LifetimeProvider`. What a
component acquires or starts in it ends with the mount. Outside a provider the hook
throws a `FrameError` with the code `invalid`.

`@frame/runtime/react` provides the lifetime of components that units provide. An
application can put `<LifetimeProvider value={lifetime}>` into its own tree.
