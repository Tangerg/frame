// Unicode mode consumes a valid surrogate pair as one code point.
const unpairedSurrogate = /\p{Surrogate}/u;

export function assertJSONUnicode(
  value: string,
  kind: "member" | "string",
  offset?: number,
): void {
  if (unpairedSurrogate.test(value)) {
    const location = offset === undefined ? "" : " at offset " + offset;
    throw new SyntaxError("invalid Unicode in JSON " + kind + location);
  }
}

export function writeNumber(value: number): string {
  if (
    !Number.isFinite(value) ||
    (Number.isInteger(value) && !Number.isSafeInteger(value))
  )
    throw new TypeError("unsafe JSON number; use bigint or ExactNumber");
  return String(value);
}
