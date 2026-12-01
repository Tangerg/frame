import { readFileSync } from "node:fs";
import { Capability, defineProcessUnit, serve } from "@frame/sdk/node";

const service = new Capability(
  JSON.parse(readFileSync("service.json", "utf8")),
);

await serve(
  defineProcessUnit({
    id: "worker",
    exports: { worker: service },
    setup() {
      return {
        worker: {
          greet(name) {
            return { greeting: `Hello, ${name}`, pid: process.pid };
          },
        },
      };
    },
  }),
);
