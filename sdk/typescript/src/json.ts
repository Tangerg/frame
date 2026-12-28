import { applyEdits, format, printParseErrorCode, visit, type ParseErrorCode } from "jsonc-parser";
import {
  assertJSONUnicode,
  jsonArrayItem,
  jsonDate,
  jsonRecordEntries,
  isSafeJSONNumber,
  jsonNumber,
  notJSON,
} from "./json-input.js";

export { isJSONObject } from "./json-input.js";

const PARSE_OPTIONS = { disallowComments: true, allowTrailingComma: false, allowEmptyContent: false };

function syntaxError(code: ParseErrorCode, offset: number): never {
  throw new SyntaxError(`invalid JSON at offset ${offset}: ${printParseErrorCode(code)}`);
}

const exactNumbers = new WeakSet<object>();

function numberFromToken(text: string, target: ExactNumber = Object.create(ExactNumber.prototype)): ExactNumber {
  Object.defineProperty(target, "text", { value: text, enumerable: true });
  exactNumbers.add(target);
  return Object.freeze(target);
}

/**
 * A JSON number that a JavaScript number cannot represent exactly. It keeps the
 * original text.
 */
export class ExactNumber {
  declare readonly text: string;

  constructor(text: string) {
    if (typeof text !== "string") throw new TypeError("an ExactNumber is made from the text of a JSON number");
    let literal = false;
    visit(
      text,
      {
        onLiteralValue(value, offset, length) {
          literal = typeof value === "number" && offset === 0 && length === text.length;
        },
        onError: syntaxError,
      },
      PARSE_OPTIONS,
    );
    if (!literal) throw new TypeError(`${JSON.stringify(text)} is not a JSON number`);
    numberFromToken(text, this);
  }

  static is(value: unknown): value is ExactNumber {
    return value !== null && typeof value === "object" && exactNumbers.has(value);
  }

  toString(): string {
    return this.text;
  }

  toJSON(): never {
    throw new TypeError("write an ExactNumber with stringifyJSON, because JSON.stringify cannot keep its digits");
  }
}

export type JSONNumber = number | bigint | ExactNumber;

export type JSONValue = null | boolean | string | JSONNumber | JSONValue[] | { [key: string]: JSONValue };

export type FrozenJSONValue =
  null | boolean | string | JSONNumber | readonly FrozenJSONValue[] | { readonly [key: string]: FrozenJSONValue };

export function isJSONNumber(value: unknown): value is JSONNumber {
  return (typeof value === "number" && Number.isFinite(value)) || typeof value === "bigint" || ExactNumber.is(value);
}

export function jsonNumberLiteral(value: JSONNumber): string {
  if (!isJSONNumber(value)) throw notJSON(value, "number");
  return typeof value === "object" ? value.text : String(value);
}

class DecimalValue {
  readonly negative: boolean;
  readonly digits: string;
  readonly exponent: bigint;

  constructor(literal: string) {
    const exponentAt = literal.search(/[eE]/);
    const mantissa = exponentAt < 0 ? literal : literal.slice(0, exponentAt);
    const pointAt = mantissa.indexOf(".");
    const fraction = pointAt < 0 ? 0 : mantissa.length - pointAt - 1;
    const coefficient = mantissa.replace("-", "").replace(".", "");
    // The expression /0+$/ takes quadratic time when many zeros come first.
    let end = coefficient.length;
    while (end > 0 && coefficient[end - 1] === "0") {
      end--;
    }
    this.digits = coefficient.slice(0, end).replace(/^0+/, "");
    this.negative = this.digits.length > 0 && literal.startsWith("-");
    const trailingZeros = coefficient.length - end;
    this.exponent =
      this.digits.length === 0
        ? 0n
        : (exponentAt < 0 ? 0n : BigInt(literal.slice(exponentAt + 1))) - BigInt(fraction) + BigInt(trailingZeros);
  }

  compare(other: DecimalValue): number {
    if (this.negative !== other.negative) return this.negative ? -1 : 1;
    let magnitude: number;
    if (this.digits.length === 0 || other.digits.length === 0) {
      magnitude = Math.sign(this.digits.length - other.digits.length);
    } else {
      const leftOrder = BigInt(this.digits.length) + this.exponent;
      const rightOrder = BigInt(other.digits.length) + other.exponent;
      if (leftOrder !== rightOrder) {
        magnitude = leftOrder < rightOrder ? -1 : 1;
      } else {
        const width = Math.max(this.digits.length, other.digits.length);
        const left = this.digits.padEnd(width, "0");
        const right = other.digits.padEnd(width, "0");
        magnitude = left === right ? 0 : left < right ? -1 : 1;
      }
    }
    return magnitude === 0 ? 0 : this.negative ? -magnitude : magnitude;
  }

  isInteger(): boolean {
    return this.exponent >= 0n;
  }
}

export function compareJSONNumbers(left: JSONNumber, right: JSONNumber): number {
  if (typeof left === "number" && typeof right === "number" && Number.isFinite(left) && Number.isFinite(right)) {
    return left === right ? 0 : left < right ? -1 : 1;
  }
  return new DecimalValue(jsonNumberLiteral(left)).compare(new DecimalValue(jsonNumberLiteral(right)));
}

export function isJSONInteger(value: unknown): boolean {
  if (typeof value === "number") return Number.isInteger(value);
  if (typeof value === "bigint") return true;
  return ExactNumber.is(value) && new DecimalValue(value.text).isInteger();
}

export function equalJSON(left: unknown, right: unknown): boolean {
  return jsonEqualityKey(left) === jsonEqualityKey(right);
}

/** Equal JSON values have equal keys. The key is not JSON. */
export function jsonEqualityKey(value: unknown): string | undefined {
  return value === undefined ? undefined : new JSONWriter(sortedOrder, normalizedDecimal).encode(value);
}

function normalizedDecimal(literal: string): string {
  const { negative, digits, exponent } = new DecimalValue(literal);
  if (digits.length === 0) return "0";
  return (negative ? "-" : "") + digits + "e" + exponent;
}

/** Throws RangeError for a number that JavaScript cannot represent exactly. */
export function projectNumber(value: unknown): number {
  if (!isJSONNumber(value)) throw notJSON(value, "number");
  const projected = typeof value === "number" ? value : Number(jsonNumberLiteral(value));
  if (!isSafeJSONNumber(projected) || (typeof value !== "number" && compareJSONNumbers(value, projected) !== 0)) {
    throw new RangeError(`a JavaScript number cannot represent ${jsonNumberLiteral(value)} exactly`);
  }
  return projected;
}

export type ProjectedJSONValue =
  null | boolean | string | number | ProjectedJSONValue[] | { [key: string]: ProjectedJSONValue };

/**
 * Returns a copy whose numbers are JavaScript numbers. Throws RangeError for a
 * number that one cannot represent exactly.
 */
export function projectNumbers(input: unknown): ProjectedJSONValue {
  const ancestors = new Set<object>();
  function project(value: unknown): ProjectedJSONValue {
    if (isJSONNumber(value)) return projectNumber(value);
    if (value === null || typeof value === "boolean") return value;
    if (typeof value === "string") {
      assertJSONUnicode(value, "string");
      return value;
    }
    if (typeof value !== "object") throw notJSON(value);
    if (ancestors.has(value)) throw new TypeError("cyclic JSON value");
    ancestors.add(value);
    let projected: ProjectedJSONValue;
    if (Array.isArray(value)) {
      const items: ProjectedJSONValue[] = [];
      const length = value.length;
      for (let index = 0; index < length; index++) {
        if (!Object.hasOwn(value, index)) throw new TypeError(`item ${index} of a JSON array is missing`);
        items.push(project(value[index]));
      }
      projected = items;
    } else {
      projected = Object.fromEntries(
        jsonRecordEntries(value).map(([key, child]) => {
          assertJSONUnicode(key, "member");
          return [key, project(child)];
        }),
      );
    }
    ancestors.delete(value);
    return projected;
  }
  return project(input);
}

/**
 * Copies an input before validation. Unlike cloneJSON, it keeps undefined members
 * and array holes.
 */
export function captureJSONInput(input: unknown): unknown {
  return capture(input, "input");
}

export function cloneJSON(value: unknown): JSONValue | undefined {
  return value === undefined ? value : capture(value, "wire");
}

function wireScalar(value: unknown): JSONValue {
  if (value === null || typeof value === "boolean") return value;
  if (typeof value === "string") {
    assertJSONUnicode(value, "string");
    return value;
  }
  if (typeof value === "number") return jsonNumber(value);
  if (typeof value === "bigint" || ExactNumber.is(value)) {
    const literal = jsonNumberLiteral(value);
    return readNumber(literal, Number(literal));
  }
  throw notJSON(value);
}

function capture(input: unknown, mode: "wire"): JSONValue;
function capture(input: unknown, mode: "input"): unknown;
function capture(input: unknown, mode: "wire" | "input"): unknown {
  const ancestors = new Set<object>();
  function copy(value: unknown): unknown {
    if (value === null || typeof value !== "object" || ExactNumber.is(value)) {
      return mode === "wire" ? wireScalar(value) : value;
    }
    if (value instanceof Date) return jsonDate(value);
    if (ancestors.has(value)) throw new TypeError("cyclic JSON value");
    ancestors.add(value);
    let result: object;
    if (Array.isArray(value)) {
      const items: unknown[] = [];
      items.length = value.length;
      for (let index = 0; index < items.length; index++) {
        if (mode === "wire") {
          items[index] = copy(jsonArrayItem(value, index));
        } else if (Object.hasOwn(value, index)) {
          items[index] = copy(value[index]);
        }
      }
      result = items;
    } else {
      const record = {};
      for (const [key, field] of jsonRecordEntries(value)) {
        if (mode === "wire") {
          if (field === undefined) continue;
          assertJSONUnicode(key, "member");
        }
        setMember(record, key, copy(field));
      }
      result = record;
    }
    ancestors.delete(value);
    return result;
  }
  return copy(input);
}

export function freezeJSON(value: unknown): FrozenJSONValue | undefined {
  const copy = cloneJSON(value);
  return copy === undefined ? copy : freezeTree(copy);
}

export function parseFrozenJSON(text: string): FrozenJSONValue {
  return freezeTree(parseJSON(text));
}

function freezeTree(value: JSONValue): FrozenJSONValue {
  if (value !== null && typeof value === "object" && !Object.isFrozen(value)) {
    for (const child of Object.values(value)) {
      freezeTree(child);
    }
    Object.freeze(value);
  }
  return value;
}

function readNumber(raw: string, value: number): JSONNumber {
  if (isSafeJSONNumber(value) && String(value) === raw) return value;
  if (/^-?\d+$/.test(raw) && raw !== "-0") return BigInt(raw);
  return numberFromToken(raw);
}

function setMember(record: Record<string, unknown>, key: string, value: unknown): void {
  if (key in Object.prototype) {
    Object.defineProperty(record, key, { value, enumerable: true, configurable: true, writable: true });
  } else {
    record[key] = value;
  }
}

export function parseJSON(text: string): JSONValue {
  if (typeof text !== "string") throw new TypeError("parseJSON takes a string");
  const open: Array<JSONValue[] | Record<string, JSONValue>> = [];
  let member = "";
  let root: JSONValue = null;
  const place = (value: JSONValue): void => {
    const parent = open.at(-1);
    if (parent === undefined) {
      root = value;
    } else if (Array.isArray(parent)) {
      parent.push(value);
    } else {
      setMember(parent, member, value);
    }
  };
  visit(
    text,
    {
      onObjectBegin() {
        const value: Record<string, JSONValue> = {};
        place(value);
        open.push(value);
      },
      onObjectProperty(name, offset) {
        assertJSONUnicode(name, "member", offset);
        if (Object.hasOwn(open.at(-1)!, name)) {
          throw new SyntaxError(`duplicate JSON member ${JSON.stringify(name)} at offset ${offset}`);
        }
        member = name;
      },
      onArrayBegin() {
        const value: JSONValue[] = [];
        place(value);
        open.push(value);
      },
      onObjectEnd() {
        open.pop();
      },
      onArrayEnd() {
        open.pop();
      },
      onLiteralValue(value: unknown, offset, length) {
        if (typeof value === "string") assertJSONUnicode(value, "string", offset);
        place(
          typeof value === "number" ? readNumber(text.slice(offset, offset + length), value) : (value as JSONValue),
        );
      },
      onError: syntaxError,
    },
    PARSE_OPTIONS,
  );
  return root;
}

/** Unlike JSON.stringify, this writes bigint and ExactNumber values exactly. */
export function stringifyJSON(value: unknown): string {
  return new JSONWriter(insertionOrder).encode(value);
}

/** Sorts the keys of every object. Numbers keep their spelling, so 1 and 1.0 differ. */
export function canonicalJSON(value: unknown): string {
  return new JSONWriter(sortedOrder).encode(value);
}

type EntryOrder = (entries: [string, unknown][]) => [string, unknown][];

const insertionOrder: EntryOrder = (entries) => entries;
const sortedOrder: EntryOrder = (entries) =>
  entries.sort(([left], [right]) => (left < right ? -1 : left > right ? 1 : 0));

class JSONWriter {
  readonly #order: EntryOrder;
  readonly #normalizeNumber: ((literal: string) => string) | undefined;
  readonly #ancestors = new Set<object>();
  #text = "";

  constructor(order: EntryOrder, normalizeNumber?: (literal: string) => string) {
    this.#order = order;
    this.#normalizeNumber = normalizeNumber;
  }

  encode(value: unknown): string {
    if (value === undefined) throw notJSON(value);
    this.#write(value);
    return this.#text;
  }

  #write(value: unknown): void {
    if (value === null) {
      this.#text += "null";
      return;
    }
    switch (typeof value) {
      case "string":
        assertJSONUnicode(value, "string");
        this.#text += JSON.stringify(value);
        return;
      case "boolean":
        this.#text += String(value);
        return;
      case "bigint":
        this.#writeNumber(String(value));
        return;
      case "number":
        this.#writeNumber(String(jsonNumber(value)));
        return;
      case "object":
        this.#writeObject(value);
        return;
      default:
        throw notJSON(value);
    }
  }

  #writeNumber(literal: string): void {
    this.#text += this.#normalizeNumber?.(literal) ?? literal;
  }

  #writeObject(value: object): void {
    if (ExactNumber.is(value)) {
      this.#writeNumber(value.text);
      return;
    }
    if (value instanceof Date) {
      this.#write(jsonDate(value));
      return;
    }
    if (this.#ancestors.has(value)) throw new TypeError("cyclic JSON value");
    this.#ancestors.add(value);
    if (Array.isArray(value)) {
      this.#writeArray(value);
    } else {
      this.#writeRecord(value);
    }
    this.#ancestors.delete(value);
  }

  #writeArray(value: unknown[]): void {
    const length = value.length;
    this.#text += "[";
    for (let index = 0; index < length; index++) {
      if (index > 0) this.#text += ",";
      this.#write(jsonArrayItem(value, index));
    }
    this.#text += "]";
  }

  #writeRecord(value: object): void {
    let separator = "{";
    for (const [key, field] of this.#order(jsonRecordEntries(value))) {
      if (field === undefined) continue;
      assertJSONUnicode(key, "member");
      this.#text += separator + JSON.stringify(key) + ":";
      separator = ",";
      this.#write(field);
    }
    this.#text += separator === "{" ? "{}" : "}";
  }
}

export function prettyJSON(value: unknown): string {
  return formatJSONText(stringifyJSON(value));
}

/** Changes only whitespace, so numbers keep their text. */
export function formatJSONText(source: string): string {
  return applyEdits(source, format(source, undefined, { tabSize: 2, insertSpaces: true, eol: "\n" }));
}
