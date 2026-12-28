import { readResponseBytes } from "@frame/sdk/browser";
import { contribution, defineUnit, type Unit } from "@frame/sdk";
import {
  files,
  converters,
  validators,
  MARKDOWN_FORMAT,
  MAX_DOCUMENT_BYTES,
  CONVERTER_UNIT,
  VALIDATOR_UNIT,
  sha256,
  type Converter,
  type FileReader,
  type Validator,
} from "./contracts";
import type { SourceConfiguration } from "./contracts.generated";

const MARKDOWN_CONVERTER = Object.freeze({ format: MARKDOWN_FORMAT, priority: 10 });
const TITLE_RULE = Object.freeze({ name: "title", order: 10 });

function source(value: unknown): SourceConfiguration {
  if (value === null || typeof value !== "object" || !("assetBase" in value) || typeof value.assetBase !== "string") {
    throw new TypeError("the configuration needs the text assetBase");
  }
  const url = new URL(value.assetBase);
  if (!["http:", "https:"].includes(url.protocol) || url.username || url.password) {
    throw new TypeError("assetBase must be an HTTP address without a user name and a password");
  }
  return { assetBase: url.href };
}

export const fileReader = defineUnit({
  id: "files",
  imports: {},
  exports: { files },
  setup(context) {
    const configuration = source(context.configuration);
    const read: FileReader = async (reference, signal) => {
      if (!/^[a-z][a-z0-9-]*\.md$/.test(reference.path)) {
        throw new TypeError(`${reference.path} is not the name of a Markdown file`);
      }
      signal.throwIfAborted();
      const response = await fetch(new URL(reference.path, configuration.assetBase), { signal, redirect: "error" });
      if (!response.ok) throw new Error(`loading ${reference.path} failed with status ${response.status}`);
      const bytes = await readResponseBytes(response, MAX_DOCUMENT_BYTES);
      signal.throwIfAborted();
      if ((await sha256(bytes)) !== reference.revision) {
        throw new Error(`${reference.path} does not have the revision ${reference.revision}`);
      }
      return new TextDecoder("utf-8", { fatal: true }).decode(bytes);
    };
    return { files: read };
  },
});

export const converter = defineUnit({
  id: CONVERTER_UNIT,
  imports: { files },
  exports: { [MARKDOWN_CONVERTER.format]: converters },
  setup(context) {
    const read = context.imports.files;
    const convert: Converter = async (reference, signal) => {
      const text = await read(reference, signal);
      signal.throwIfAborted();
      const lines = text.trimEnd().split("\n");
      const title = lines[0]?.startsWith("# ") ? lines[0].slice(2) : "";
      const escape = (value: string) =>
        value.replaceAll(
          /[&<>"']/g,
          (character) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[character]!,
        );
      return {
        title,
        html: lines
          .map((line) => (line.startsWith("# ") ? `<h1>${escape(line.slice(2))}</h1>` : `<p>${escape(line)}</p>`))
          .join("\n"),
      };
    };
    return { [MARKDOWN_CONVERTER.format]: contribution(MARKDOWN_CONVERTER, convert) };
  },
});

export const validator = defineUnit({
  id: VALIDATOR_UNIT,
  imports: {},
  exports: { [TITLE_RULE.name]: validators },
  setup() {
    const validate: Validator = async (document, signal) => {
      signal.throwIfAborted();
      return document.title ? [] : [{ rule: TITLE_RULE.name, message: "A document title is required." }];
    };
    return { [TITLE_RULE.name]: contribution(TITLE_RULE, validate) };
  },
});

export class PartialSetupFailure extends Error {
  constructor(readonly releasedURL: string) {
    super("this unit always fails, to show that its cleanup runs");
    this.name = "PartialSetupFailure";
  }
}

export const partial = defineUnit({
  id: "partial",
  imports: {},
  exports: { partial: validators },
  setup(context) {
    let url: string | undefined;
    context.lifetime.cleanup(() => {
      if (url) URL.revokeObjectURL(url);
    }, "partial setup Blob URL");
    url = URL.createObjectURL(new Blob(["unpublished result"]));
    throw new PartialSetupFailure(url);
  },
});

export const units: readonly Unit[] = Object.freeze([fileReader, converter, validator, partial]);
