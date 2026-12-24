import { DIGEST_PATTERN, MAX_NAME_BYTES } from "./author.generated.js";

const digestPattern = new RegExp(DIGEST_PATTERN);
export const NAME_RULE = `must have 1 to ${MAX_NAME_BYTES} bytes of UTF-8 without spaces and control characters`;

export function validName(value: unknown): value is string {
  return (
    typeof value === "string" &&
    value.length > 0 &&
    value.length <= MAX_NAME_BYTES &&
    !/[\p{White_Space}\p{Cc}\p{Surrogate}]/u.test(value) &&
    new TextEncoder().encode(value).byteLength <= MAX_NAME_BYTES
  );
}

export function validDigest(value: unknown): value is string {
  return typeof value === "string" && digestPattern.test(value);
}

export function identity(value: string, label: string): string {
  if (!validName(value)) throw new TypeError(`${label} ${NAME_RULE}`);
  return value;
}
