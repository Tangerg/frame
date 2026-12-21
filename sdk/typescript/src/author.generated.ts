// Code generated from frame/sdk/go. DO NOT EDIT.

export const MAX_NAME_BYTES = 256;
export const DIGEST_PATTERN = "^[0-9a-f]{64}$";
export const DEFAULT_LIFETIME_WORK = 4096;
export const DEFAULT_LIFETIME_RESOURCES = 4096;
export const MAX_CLOSE_FAILURES = 32;

export function captureContractRef(source: ContractRef): ContractRef {
  return Object.freeze({
    ["name"]: source["name"],
    ["version"]: source["version"],
    ["digest"]: source["digest"],
    ["kind"]: source["kind"],
    ["mode"]: source["mode"],
  });
}

export function sameContract(left: ContractRef, right: ContractRef): boolean {
  return left["name"] === right["name"] &&
    left["version"] === right["version"] &&
    left["digest"] === right["digest"] &&
    left["kind"] === right["kind"] &&
    left["mode"] === right["mode"];
}

export const ContractKindValues = Object.freeze([
  "service",
  "point",
  "event",
] as const);
export type ContractKind = (typeof ContractKindValues)[number];

export const ContractModeValues = Object.freeze([
  "native",
  "portable",
] as const);
export type ContractMode = (typeof ContractModeValues)[number];

export interface ContractRef {
  readonly name: string;
  readonly version: string;
  readonly digest: Digest;
  readonly kind: ContractKind;
  readonly mode: ContractMode;
}

export type Digest = string;

export const ReleaseStateValues = Object.freeze([
  "released",
  "unconfirmed",
] as const);
export type ReleaseState = (typeof ReleaseStateValues)[number];
