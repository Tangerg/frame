export function assertJSONUnicode(value: string, kind: "member" | "string", offset?: number): void {
  if (!value.isWellFormed()) {
    const location = offset === undefined ? "" : " at offset " + offset;
    throw new SyntaxError("invalid Unicode in JSON " + kind + location);
  }
}

export function writeNumber(value: number): string {
  if (!Number.isFinite(value) || (Number.isInteger(value) && !Number.isSafeInteger(value)))
    throw new TypeError("unsafe JSON number; use bigint or ExactNumber");
  return String(value);
}

// Custom presentation methods cannot replace the instant being admitted.
export function jsonDate(value: Date): string | null {
  return Number.isNaN(Date.prototype.getTime.call(value)) ? null : Date.prototype.toISOString.call(value);
}

export function jsonArrayItem(value: readonly unknown[], index: number): unknown {
  return Object.hasOwn(value, index) ? (value[index] ?? null) : null;
}
