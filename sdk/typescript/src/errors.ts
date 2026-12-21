import { validName } from "./identity.js";

export type ErrorCode = "invalid" | "closed" | "contract_mismatch" | "capacity" | "close_failed" | "close_unconfirmed";

export class FrameError extends Error {
  readonly code: ErrorCode;

  constructor(code: ErrorCode, message: string, options?: ErrorOptions) {
    super(message, options);
    this.name = "FrameError";
    this.code = code;
  }
}

/**
 * A business owner's definite answer that it did not perform a request.
 * Transports deliver it unchanged; every other handler failure leaves the
 * outcome unknown.
 */
export class Refusal extends Error {
  readonly code: string;

  constructor(code: string, message: string) {
    super(message);
    if (!validName(code) || !message.isWellFormed())
      throw new TypeError("refusal needs a bounded code and a well-formed message");
    this.name = "Refusal";
    this.code = code;
    Object.freeze(this);
  }
}
