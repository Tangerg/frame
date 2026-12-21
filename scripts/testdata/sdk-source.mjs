import { registerHooks } from "node:module";

// Go projection tests run before npm builds dist. Resolve only SDK source
// modules and their emitted sibling names through Node's type stripping.
const source = new URL("../../sdk/typescript/src/", import.meta.url);
registerHooks({
  resolve(specifier, context, nextResolve) {
    if (specifier === "@frame/sdk") return nextResolve(new URL("index.ts", source).href, context);
    if (specifier === "@frame/sdk/json") return nextResolve(new URL("json.ts", source).href, context);
    if (context.parentURL?.startsWith(source.href) && specifier.startsWith("./") && specifier.endsWith(".js"))
      return nextResolve(specifier.slice(0, -3) + ".ts", context);
    return nextResolve(specifier, context);
  },
});
