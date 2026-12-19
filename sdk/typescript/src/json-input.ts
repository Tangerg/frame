export function assertJSONUnicode(value: string, kind: "member" | "string", offset?: number): void {
  if (!value.isWellFormed()) {
    const location = offset === undefined ? "" : " at offset " + offset;
    throw new SyntaxError("invalid Unicode in JSON " + kind + location);
  }
}

export function isSafeJSONNumber(value: number): boolean {
  return Number.isFinite(value) && (!Number.isInteger(value) || Number.isSafeInteger(value));
}

export function jsonNumber(value: number): number {
  if (!isSafeJSONNumber(value)) throw new TypeError("unsafe JSON number; use bigint or ExactNumber");
  // Native numbers encode both zeros as "0". An explicit "-0" token is exact.
  return value === 0 ? 0 : value;
}

// Custom presentation methods cannot replace the instant being admitted.
export function jsonDate(value: Date): string | null {
  return Number.isNaN(Date.prototype.getTime.call(value)) ? null : Date.prototype.toISOString.call(value);
}

export function jsonArrayItem(value: readonly unknown[], index: number): unknown {
  return Object.hasOwn(value, index) ? (value[index] ?? null) : null;
}

/** Checks the container only. Child values are validated during capture. */
export function isJSONObject(value: unknown): value is Record<string, unknown> {
  if (value === null || typeof value !== "object" || Array.isArray(value)) return false;
  const prototype: unknown = Object.getPrototypeOf(value);
  return prototype === Object.prototype || prototype === null;
}

// Capture siblings before descending. An earlier getter can hide a later
// field, and a nested getter must not replace a sibling already read.
export function jsonRecordEntries(value: object): [string, unknown][] {
  if (!isJSONObject(value)) throw new TypeError("JSON object must be a plain record");
  return Object.entries(value);
}
