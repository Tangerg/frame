import * as protocol from "./contracts.generated";
import { readResponseBytes } from "@frame/sdk/browser";
import { select } from "@frame/runtime/browser";
import { connectAuthor } from "@frame/runtime/browser/author";
import { inspectors, inspectorUnit, pngFormat } from "./contracts";
import type { Bootstrap, ExitScope, SourceConfiguration } from "./contracts.generated";

const sampleImage = "sample.png";
const maximumImageBytes = 4 << 20;
const pngSelection = "image.png/1";

export function openDevelopment(bootstrap: Bootstrap & SourceConfiguration, report: (error: unknown) => void) {
  const client = connectAuthor(bootstrap, protocol, report);
  let inspector: ExitScope | undefined;
  const query = async () => {
    if (!inspector) throw new Error("call prepare before query");
    const task = client.query(inspector, {
      points: [inspectors.ref],
      select: (snapshot) => [
        select(
          snapshot,
          inspectors,
          pngSelection,
          (choices) => choices.filter(({ metadata }) => metadata.format === pngFormat).slice(0, 1),
          (value) => {
            if (!value || typeof value !== "object" || !("format" in value) || typeof value.format !== "string") {
              throw new TypeError("the metadata of an inspector needs the text format");
            }
            return { format: value.format };
          },
        ),
      ],
      async call(use) {
        const inspector = use.objects[0];
        if (!inspector) throw new Error(`there is no inspector for ${pngFormat}`);
        return use.with(inspector, inspectors, async (inspect, signal) => {
          const response = await fetch(new URL(sampleImage, bootstrap.assetBase), { signal, redirect: "error" });
          if (!response.ok) throw new Error(`loading ${sampleImage} failed with status ${response.status}`);
          return inspect(await readResponseBytes(response, maximumImageBytes), signal);
        });
      },
    });
    try {
      return await task.run();
    } finally {
      await task.close();
    }
  };
  return {
    async prepare() {
      inspector = await client.activate(inspectorUnit);
      return query();
    },
    query,
    close: client.close,
  };
}
