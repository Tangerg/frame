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
