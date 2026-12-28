import * as protocol from "./contracts.generated";
import { readResponseBytes } from "@frame/sdk/browser";
import { select } from "@frame/runtime/browser";
import { connectAuthor } from "@frame/runtime/browser/author";
import { inspectors, INSPECTOR_UNIT, PNG_FORMAT } from "./contracts";
import type { Bootstrap, ExitScope, SourceConfiguration } from "./contracts.generated";

const SAMPLE_IMAGE = "sample.png";
const MAX_IMAGE_BYTES = 4 << 20;
const PNG_SELECTION = "image.png/1";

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
          PNG_SELECTION,
          (choices) => choices.filter(({ metadata }) => metadata.format === PNG_FORMAT).slice(0, 1),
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
        if (!inspector) throw new Error(`there is no inspector for ${PNG_FORMAT}`);
        return use.with(inspector, inspectors, async (inspect, signal) => {
          const response = await fetch(new URL(SAMPLE_IMAGE, bootstrap.assetBase), { signal, redirect: "error" });
          if (!response.ok) throw new Error(`loading ${SAMPLE_IMAGE} failed with status ${response.status}`);
          return inspect(await readResponseBytes(response, MAX_IMAGE_BYTES), signal);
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
      inspector = await client.activate(INSPECTOR_UNIT);
      return query();
    },
    query,
    close: client.close,
  };
}
