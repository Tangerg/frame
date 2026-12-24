import { NAME_RULE, validName } from "./identity.js";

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
 * Thrown by a handler that did not perform the request. The caller receives it
 * unchanged. After any other failure the caller cannot know the outcome.
 */
export class Refusal extends Error {
  readonly code: string;

  constructor(code: string, message: string) {
    super(message);
    if (!validName(code)) throw new TypeError("the code of a refusal " + NAME_RULE);
    if (!message.isWellFormed()) throw new TypeError("the message of a refusal is not valid Unicode");
    this.name = "Refusal";
    this.code = code;
    Object.freeze(this);
  }
}
