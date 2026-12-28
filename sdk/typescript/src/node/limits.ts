import { jsonNumberLiteral, isJSONNumber, type FrozenJSONValue, type JSONValue } from "../json.js";
import { assertJSONUnicode, jsonArrayItem, jsonDate, jsonRecordEntries, jsonNumber, notJSON } from "../json-input.js";
import { PROFILE } from "./profile.generated.js";

export const PORTABLE_LIMITS = Object.freeze({ ...PROFILE.limits });

export function exceeded(name: string, maximum: number): never {
  throw new RangeError(`${name} must not exceed ${maximum}`);
}

function checkNumber(number: string): void {
  if (number.length > PORTABLE_LIMITS.maxNumberBytes) exceeded("the bytes of a number", PORTABLE_LIMITS.maxNumberBytes);
  const index = number.search(/[eE]/);
  if (index < 0) return;
  const exponent = number.slice(index + 1).replace(/^[+-]?0*/, "");
  const maximum = String(PORTABLE_LIMITS.maxAbsExponent);
  if (exponent.length > maximum.length || (exponent.length === maximum.length && exponent > maximum)) {
    exceeded("the exponent of a number", PORTABLE_LIMITS.maxAbsExponent);
  }
}

interface JSONSize {
  nodes: number;
  depth: number;
  keys: number;
  equality: number;
  weight: number;
}

class DescriptorBytes {
  #bytes = 0;

  add(count: number): void {
    this.#bytes += count;
    if (this.#bytes > PORTABLE_LIMITS.maxDescriptorBytes) {
      exceeded("the bytes of a descriptor", PORTABLE_LIMITS.maxDescriptorBytes);
    }
  }

  encoded(value: string): void {
    if (value.length > PORTABLE_LIMITS.maxDescriptorBytes) {
      exceeded("the bytes of a descriptor", PORTABLE_LIMITS.maxDescriptorBytes);
    }
    this.add(Buffer.byteLength(JSON.stringify(value)));
  }
}

const JSON_VALUES = "the number of JSON values";
const NULL_BYTES = 4;
const TRUE_BYTES = 4;
const FALSE_BYTES = 5;
const BRACKET_BYTES = 2;
const SEPARATOR_BYTES = 1;

class JSONCapture {
  readonly size: JSONSize = { nodes: 0, depth: 0, keys: 0, equality: 0, weight: 0 };
  readonly #ancestors = new Set<object>();
  readonly #maxNodes: number;
  readonly #bytes: DescriptorBytes | undefined;

  constructor(maxNodes: number, bytes?: DescriptorBytes) {
    this.#maxNodes = maxNodes;
    this.#bytes = bytes;
  }

  visit(value: unknown, depth: number): JSONValue {
    if (value instanceof Date) value = jsonDate(value);
    if (++this.size.nodes > this.#maxNodes) exceeded(JSON_VALUES, this.#maxNodes);
    if (depth > PORTABLE_LIMITS.maxJSONDepth) exceeded("the depth of a JSON value", PORTABLE_LIMITS.maxJSONDepth);
    this.size.depth = Math.max(this.size.depth, depth);
    this.size.weight++;
    if (isJSONNumber(value)) {
      this.#number(typeof value === "number" ? String(jsonNumber(value)) : jsonNumberLiteral(value));
      return value;
    } else if (typeof value === "string") {
      this.size.weight += Buffer.byteLength(value);
      this.#bytes?.encoded(value);
      assertJSONUnicode(value, "string");
    } else if (value === null) {
      this.#bytes?.add(NULL_BYTES);
    } else if (typeof value === "boolean") {
      this.#bytes?.add(value ? TRUE_BYTES : FALSE_BYTES);
    } else {
      return this.#container(value, depth);
    }
    return value;
  }

  #number(lexeme: string): void {
    checkNumber(lexeme);
    this.size.weight += lexeme.length;
    this.#bytes?.add(lexeme.length);
  }

  #container(value: unknown, depth: number): JSONValue {
    if (typeof value !== "object" || value === null) throw notJSON(value);
    if (this.#ancestors.has(value)) throw new TypeError("cyclic JSON value");
    this.#ancestors.add(value);
    this.#bytes?.add(BRACKET_BYTES);
    const captured = Array.isArray(value) ? this.#array(value, depth) : this.#object(value, depth);
    this.#ancestors.delete(value);
    if (this.#bytes) Object.freeze(captured);
    return captured;
  }

  #array(value: readonly unknown[], depth: number): JSONValue[] {
    const length = value.length;
    if (length > this.#maxNodes - this.size.nodes) exceeded(JSON_VALUES, this.#maxNodes);
    const startWeight = this.size.weight;
    const captured: JSONValue[] = [];
    for (let index = 0; index < length; index++) {
      if (index > 0) this.#bytes?.add(SEPARATOR_BYTES);
      captured.push(this.visit(jsonArrayItem(value, index), depth + 1));
    }
    if (length > 1) {
      this.size.equality = Math.min(
        PORTABLE_LIMITS.maxEqualityWork + 1,
        this.size.equality + (length - 1) * (this.size.weight - startWeight),
      );
    }
    return captured;
  }

  #object(value: object, depth: number): Record<string, JSONValue> {
    const captured = Object.create(null) as Record<string, JSONValue>;
    let count = 0;
    for (const [key, child] of jsonRecordEntries(value)) {
      if (child === undefined) continue;
      if (count++ > 0) this.#bytes?.add(SEPARATOR_BYTES);
      this.#bytes?.encoded(key);
      assertJSONUnicode(key, "member");
      this.#bytes?.add(SEPARATOR_BYTES);
      this.size.keys++;
      this.size.weight += Math.max(1, Buffer.byteLength(key));
      captured[key] = this.visit(child, depth + 1);
    }
    return captured;
  }
}

export function captureDescriptor(value: unknown): FrozenJSONValue {
  return new JSONCapture(PORTABLE_LIMITS.maxDescriptorNodes, new DescriptorBytes()).visit(value, 1);
}

export function captureValue(source: unknown): { value: JSONValue; size: JSONSize } {
  const capture = new JSONCapture(PORTABLE_LIMITS.maxValueNodes);
  return { value: capture.visit(source, 1), size: capture.size };
}
