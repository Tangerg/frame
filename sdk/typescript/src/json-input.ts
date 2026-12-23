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
  return value === 0 ? 0 : value;
}

export function jsonDate(value: Date): string | null {
  return Number.isNaN(Date.prototype.getTime.call(value)) ? null : Date.prototype.toISOString.call(value);
}

export function jsonArrayItem(value: readonly unknown[], index: number): unknown {
  return Object.hasOwn(value, index) ? (value[index] ?? null) : null;
}

/** Accepts any plain object. It does not check the members. */
export function isJSONObject(value: unknown): value is Record<string, unknown> {
  if (value === null || typeof value !== "object" || Array.isArray(value)) return false;
  const prototype: unknown = Object.getPrototypeOf(value);
  return prototype === Object.prototype || prototype === null;
}

export function jsonRecordEntries(value: object): [string, unknown][] {
  if (!isJSONObject(value)) throw new TypeError("JSON object must be a plain record");
  return Object.entries(value);
}
