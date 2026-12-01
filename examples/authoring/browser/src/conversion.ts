import { sameContract, type Acquired } from "@frame/sdk";
import {
  compareJSONNumbers,
  isJSONInteger,
  isJSONNumber,
} from "@frame/sdk/json";
import { select, type Use } from "@frame/sdk/browser";
import type { AcquireRequest, Snapshot } from "@frame/sdk/protocol";
import type { Query } from "./author/query-task";
import type { Converted, Diagnostic, DocumentRef } from "./contracts.generated";
import { converters, validators, markdownFormat } from "./contracts";

const markdownSelectionRule = "author.markdown/1";
const validationOrderRule = "author.validation-order/1";

export interface RenderedDocument {
  readonly document: Converted;
  readonly diagnostics: readonly Diagnostic[];
  readonly url: string;
}

export function documentConversion(
  received: DocumentRef,
): Query<Acquired<RenderedDocument>> {
  const reference = Object.freeze({ ...received });
  return {
    points: [converters.ref.name, validators.ref.name],
    select: documentSelections,
    call: (use) => convert(use, reference),
  };
}

function documentSelections(snapshot: Snapshot): AcquireRequest["selections"] {
  const conversion = select(
    snapshot,
    converters,
    markdownSelectionRule,
    (choices) =>
      choices
        .filter((entry) => entry.metadata.format === markdownFormat)
        .slice(0, 1),
    (value) => {
      const metadata = value as { format?: unknown; priority?: unknown };
      if (
        typeof metadata.format !== "string" ||
        !isJSONNumber(metadata.priority) ||
        !isJSONInteger(metadata.priority)
      )
        throw new TypeError("invalid Converter metadata");
      return {
        format: metadata.format,
        priority: metadata.priority,
      };
    },
  );
  const validation = select(
    snapshot,
    validators,
    validationOrderRule,
    (choices) =>
      [...choices].sort((left, right) =>
        compareJSONNumbers(left.metadata.order, right.metadata.order),
      ),
    (value) => {
      const metadata = value as { name?: unknown; order?: unknown };
      if (
        typeof metadata.name !== "string" ||
        !isJSONNumber(metadata.order) ||
        !isJSONInteger(metadata.order)
      )
        throw new TypeError("invalid Validator metadata");
      return { name: metadata.name, order: metadata.order };
    },
  );
  if (conversion.candidates.length !== 1 || validation.candidates.length === 0)
    throw new Error("the author composition requires both Points");
  return Object.freeze([conversion, validation]);
}

function convert(
  use: Use,
  reference: DocumentRef,
): Promise<Acquired<RenderedDocument>> {
  // Closing the approved Use joins every conversion and late resource acquisition.
  return use.lifetime.run(async () => {
    const source = use.objects.find((object) =>
      sameContract(object.export.contract, converters.ref),
    );
    if (!source) throw new Error("the approved Use has no Converter");
    const document = await use.with(source, converters, (convert, signal) =>
      convert(reference, signal),
    );
    const diagnostics: Diagnostic[] = [];
    for (const object of use.objects) {
      if (sameContract(object.export.contract, validators.ref))
        diagnostics.push(
          ...(await use.with(object, validators, (validate, signal) =>
            validate(document, signal),
          )),
        );
    }
    const acquired = await use.lifetime.acquire(
      "converted HTML Blob URL",
      () => {
        const url = URL.createObjectURL(
          new Blob([document.html], { type: "text/html" }),
        );
        return { document, diagnostics, url };
      },
      (value) => URL.revokeObjectURL(value.url),
    );
    return Object.freeze({
      with: acquired.with,
      close: (signal?: AbortSignal) => use.close(signal),
      wait: (signal?: AbortSignal) => use.wait(signal),
    });
  });
}
