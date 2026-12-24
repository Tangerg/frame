import { closeFailure, type CloseOutcome, type ContractRef } from "@frame/sdk";
import type { CONTROL_ERROR_CODES } from "../protocol.generated.js";

export type RealmErrorCode = (typeof CONTROL_ERROR_CODES)[number] | "reload_required";

export class RealmError extends Error {
  readonly code: RealmErrorCode;

  constructor(code: RealmErrorCode, message: string, options?: ErrorOptions) {
    super(message, options);
    this.name = "RealmError";
    this.code = code;
  }
}

export function requestFailure(request: string, changes: boolean, problem: string, cause?: unknown): RealmError {
  const detail = cause === undefined ? problem : `${problem}: ${String(cause)}`;
  return changes
    ? new RealmError("outcome_unknown", `${request} may have taken effect: ${detail}`, { cause })
    : new RealmError("unavailable", `${request} failed: ${detail}`, { cause });
}

export function unreleased(outcomes: readonly CloseOutcome[]): RealmError {
  const problems = outcomes
    .filter(({ status }) => status !== "released")
    .map((outcome) => closeFailure(outcome)!.message);
  return new RealmError("close_unconfirmed", problems.join("; "), { cause: outcomes });
}

export function contractText({ name, version }: ContractRef): string {
  return `${name}@${version}`;
}

export function positiveInteger(value: number, name: string): number {
  if (!Number.isSafeInteger(value) || value < 1) throw new TypeError(`${name} must be a positive integer`);
  return value;
}
