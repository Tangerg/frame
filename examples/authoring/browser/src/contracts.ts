import { Point, Service } from "@frame/sdk";
import {
  documentContracts,
  type Converted,
  type ConverterMetadata,
  type Diagnostic,
  type DocumentRef,
  type ValidatorMetadata,
} from "./contracts.generated";

export type FileReader = (reference: DocumentRef, signal: AbortSignal) => Promise<string>;
export type Converter = (reference: DocumentRef, signal: AbortSignal) => Promise<Converted>;
export type Validator = (document: Converted, signal: AbortSignal) => Promise<readonly Diagnostic[]>;

export const files = new Service<FileReader>(documentContracts.files);
export const converters = new Point<ConverterMetadata, Converter>(documentContracts.converters);
export const validators = new Point<ValidatorMetadata, Validator>(documentContracts.validators);
export const MARKDOWN_FORMAT = "markdown";
export const MAX_DOCUMENT_BYTES = 4 << 20;
export const CONVERTER_UNIT = "converter";
export const VALIDATOR_UNIT = "validator";

export async function sha256(bytes: Uint8Array<ArrayBuffer>): Promise<string> {
  return Array.from(new Uint8Array(await crypto.subtle.digest("SHA-256", bytes)), (value) =>
    value.toString(16).padStart(2, "0"),
  ).join("");
}
