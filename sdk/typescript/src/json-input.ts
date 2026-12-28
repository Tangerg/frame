export function assertJSONUnicode(value: string, kind: "member" | "string", offset?: number): void {
  if (!value.isWellFormed()) {
    const location = offset === undefined ? "" : " at offset " + offset;
    throw new SyntaxError("invalid Unicode in JSON " + kind + location);
  }
}

export function notJSON(value: unknown, kind = "value"): TypeError {
  const subject = value === null || typeof value === "number" ? String(value) : `a value of type ${typeof value}`;
  return new TypeError(`${subject} is not a JSON ${kind}`);
}

export function isSafeJSONNumber(value: number): boolean {
  return Number.isFinite(value) && (!Number.isInteger(value) || Number.isSafeInteger(value));
}

export function jsonNumber(value: number): number {
  if (!isSafeJSONNumber(value)) {
    throw new TypeError(`the number ${value} is not exact in JSON; use a bigint or an ExactNumber`);
  }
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
  if (!isJSONObject(value)) throw new TypeError("a JSON object must be a plain object, not an instance of a class");
  return Object.entries(value);
}
