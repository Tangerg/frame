import * as protocol from "./contracts.generated";
import { readResponseBytes } from "@frame/sdk/browser";
import type { Bootstrap, DocumentRef, ExitScope, SourceConfiguration } from "./contracts.generated";
import { CONVERTER_UNIT, MAX_DOCUMENT_BYTES, sha256, VALIDATOR_UNIT } from "./contracts";
import { connectAuthor } from "@frame/runtime/browser/author";
import { documentConversion } from "./conversion";

export { converters, validators, sha256 } from "./contracts";
export type { RenderedDocument } from "./conversion";

const SAMPLE_PATH = "hello.md";

export function openDevelopment(bootstrap: Bootstrap & SourceConfiguration, report: (error: unknown) => void) {
  const client = connect(bootstrap, report);
  let converter: ExitScope | undefined;
  const query = async () => {
    if (!converter) throw new Error("call prepare before query");
    const response = await fetch(new URL(SAMPLE_PATH, bootstrap.assetBase), { redirect: "error" });
    if (!response.ok) throw new Error(`loading ${SAMPLE_PATH} failed with status ${response.status}`);
    const reference = {
      path: SAMPLE_PATH,
      revision: await sha256(await readResponseBytes(response, MAX_DOCUMENT_BYTES)),
    };
    const task = client.createConversion(converter, reference);
    try {
      const converted = await task.run();
      return await converted.with(({ source, document, diagnostics }) => ({ source, document, diagnostics }));
    } finally {
      await task.close();
    }
  };
  return {
    async prepare() {
      converter = await client.activate(CONVERTER_UNIT);
      await client.activate(VALIDATOR_UNIT);
      return await query();
    },
    query,
    close: client.close,
  };
}

export function connect(bootstrap: Bootstrap, report?: (error: unknown) => unknown) {
  const client = connectAuthor(bootstrap, protocol, report);
  return Object.assign(client, {
    activity: () => client.request(protocol.httpRequest("activity", undefined)),
    createConversion(converter: ExitScope, reference: DocumentRef) {
      return client.query(converter, documentConversion(reference));
    },
  });
}
