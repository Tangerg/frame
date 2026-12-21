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
