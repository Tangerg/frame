import { sameContract, type Acquired } from "@frame/sdk";
import { compareJSONNumbers } from "@frame/sdk/json";
import { select, type Use } from "@frame/runtime/browser";
import type { AcquireRequest, Snapshot } from "@frame/runtime/protocol";
import type { Query } from "@frame/runtime/browser/author";
import { decodeWireValue, type Converted, type Diagnostic, type DocumentRef } from "./contracts.generated";
import { converters, validators, MARKDOWN_FORMAT } from "./contracts";

const MARKDOWN_SELECTION_RULE = "author.markdown/1";
const VALIDATION_ORDER_RULE = "author.validation-order/1";

export interface RenderedDocument {
  readonly source: DocumentRef;
  readonly document: Converted;
  readonly diagnostics: readonly Diagnostic[];
  readonly url: string;
}

export function documentConversion(received: DocumentRef): Query<Acquired<RenderedDocument>> {
  const reference = Object.freeze({ ...received });
  return {
    points: [converters.ref, validators.ref],
    select: documentSelections,
    call: (use) => convert(use, reference),
  };
}

function documentSelections(snapshot: Snapshot): AcquireRequest["selections"] {
  const conversion = select(
    snapshot,
    converters,
    MARKDOWN_SELECTION_RULE,
    (choices) => choices.filter((entry) => entry.metadata.format === MARKDOWN_FORMAT).slice(0, 1),
    (value) => decodeWireValue("ConverterMetadata", value),
  );
  const validation = select(
    snapshot,
    validators,
    VALIDATION_ORDER_RULE,
    (choices) => [...choices].sort((left, right) => compareJSONNumbers(left.metadata.order, right.metadata.order)),
    (value) => decodeWireValue("ValidatorMetadata", value),
  );
  if (conversion.publicationIds.length !== 1 || validation.publicationIds.length === 0) {
    throw new Error(`activate a converter for ${MARKDOWN_FORMAT} and a validator first`);
  }
  return Object.freeze([conversion, validation]);
}

function convert(use: Use, received: DocumentRef): Promise<Acquired<RenderedDocument>> {
  return use.lifetime.run(async () => {
    const reference = decodeWireValue("DocumentRef", received);
    const converter = use.objects.find((object) => sameContract(object.contract, converters.ref));
    if (!converter) throw new Error("the Use has no converter");
    const converted = await use.with(converter, converters, (convert, signal) => convert(reference, signal));
    const document = Object.freeze(decodeWireValue("Converted", { ...converted }));
    const diagnostics: Diagnostic[] = [];
    for (const object of use.objects) {
      if (!sameContract(object.contract, validators.ref)) continue;
      const findings = await use.with(object, validators, (validate, signal) => validate(document, signal));
      for (const finding of findings) {
        diagnostics.push(Object.freeze(decodeWireValue("Diagnostic", { ...finding })));
      }
    }
    const acquired = await use.lifetime.acquire(
      "converted HTML Blob URL",
      () => {
        const url = URL.createObjectURL(new Blob([document.html], { type: "text/html" }));
        return Object.freeze({ source: reference, document, diagnostics: Object.freeze(diagnostics), url });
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
