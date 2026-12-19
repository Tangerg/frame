import { Refusal } from "@frame/sdk";
import { Capability, serve } from "@frame/sdk/node";
import declaration from "./duplex.json" with { type: "json" };

const service = new Capability(declaration);
await serve({
  id: "worker",
  imports: { upstream: service },
  exports: { relay: service },
  setup({ imports }) {
    return {
      relay: {
        read(input, { signal, emit }) {
          if (input === "refuse") {
            signal.addEventListener("abort", () => void emit("late").catch(() => {}), { once: true });
            throw new Refusal("quota_exhausted", "no seats remain");
          }
          return imports.upstream.read(input, { signal, onChunk: emit });
        },
        replace(input, { signal, commandID }) {
          return imports.upstream.replace(input, { signal, commandID });
        },
        wait(input, { signal }) {
          return imports.upstream.wait(input, { signal });
        },
        probe(input, { signal }) {
          return imports.upstream.probe(input, { signal });
        },
      },
    };
  },
});
