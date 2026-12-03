import * as protocol from "./contracts.generated";
import { readResponseBytes } from "@frame/sdk/browser";
import type {
  Bootstrap,
  DocumentRef,
  Execution,
  SourceConfiguration,
} from "./contracts.generated";
import {
  converterUnit,
  maximumDocumentBytes,
  sha256,
  validatorUnit,
} from "./contracts";
import { connectAuthor } from "@frame/sdk/browser/author";
import { documentConversion } from "./conversion";

export { converters, validators, sha256 } from "./contracts";
export type { RenderedDocument } from "./conversion";

const samplePath = "hello.md";

export function openDevelopment(
  bootstrap: Bootstrap & SourceConfiguration,
  report: (error: unknown) => void,
) {
  const client = connect(bootstrap, report);
  let converter: Execution | undefined;
  const query = async () => {
    if (!converter) throw new Error("prepare the converter before querying");
    const response = await fetch(new URL(samplePath, bootstrap.assetBase), {
      redirect: "error",
    });
    if (!response.ok)
      throw new Error(`sample document returned HTTP ${response.status}`);
    const reference = {
      path: samplePath,
      revision: await sha256(
        await readResponseBytes(response, maximumDocumentBytes),
      ),
    };
    const task = client.createConversion(converter, reference);
    try {
      const converted = await task.run();
      return await converted.with(({ document, diagnostics }) => ({
        document,
        diagnostics,
      }));
    } finally {
      await task.close();
    }
  };
  return {
    async prepare() {
      converter = await client.activate(converterUnit);
      await client.activate(validatorUnit);
      return await query();
    },
    query,
    close: client.close,
  };
}

export function connect(
  bootstrap: Bootstrap,
  report?: (error: unknown) => unknown,
) {
  const client = connectAuthor(bootstrap, protocol, report);
  return Object.assign(client, {
    activity: () => client.request(protocol.httpRequest("activity", undefined)),
    createConversion(converter: Execution, reference: DocumentRef) {
      return client.query(converter, documentConversion(reference));
    },
  });
}
