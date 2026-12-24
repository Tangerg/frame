import { Decimal } from "decimal.js";
import { compilePattern } from "./pattern.js";
import { compileFormat } from "./format.js";
import { profile } from "./profile.generated.js";
import {
  isJSONNumber as numeric,
  canonicalJSON,
  isJSONObject,
  jsonEqualityKey,
  isJSONInteger,
  compareJSONNumbers,
  jsonNumberLiteral,
  stringifyJSON,
  type JSONNumber,
  type JSONValue,
} from "../json.js";
import { captureDescriptor, captureValue, exceeded, PORTABLE_LIMITS } from "./limits.js";

export class SchemaMismatch extends Error {
  constructor(message: string, options?: ErrorOptions) {
    super(message, options);
    this.name = "SchemaMismatch";
  }
}

const PrivateDecimal = Decimal.clone({ defaults: true });

function multipleOf(value: JSONNumber, divisor: JSONNumber): boolean {
  return new PrivateDecimal(jsonNumberLiteral(value)).mod(jsonNumberLiteral(divisor)).isZero();
}

type Keyword = (typeof profile.schema.keywords)[number][1];
const keywords = new Map<string, Keyword>(profile.schema.keywords);

function pointerToken(key: string): string {
  return key.replaceAll("~", "~0").replaceAll("/", "~1");
}
function localReference(value: unknown): string {
  if (typeof value !== "string" || (value !== "#" && !value.startsWith("#/")))
    throw new Error('$ref must be "#" or start with "#/"');
  return value;
}
function sizeConstraint(key: string, field: unknown): number {
  if (
    !numeric(field) ||
    !isJSONInteger(field) ||
    compareJSONNumbers(field, 0) < 0 ||
    compareJSONNumbers(field, PORTABLE_LIMITS.maxSizeConstraint) > 0
  )
    throw new Error(`${key} must be an integer from 0 to ${PORTABLE_LIMITS.maxSizeConstraint}`);
  return Number(jsonNumberLiteral(field));
}
function unimplemented(key: string): never {
  throw new Error(`the SDK does not implement the schema keyword ${key}`);
}

type Predicate = (value: JSONValue) => boolean;
type Verdicts = ReadonlyMap<number, boolean>;
type Condition = (results: Verdicts) => boolean;
type Rule<T> = { readonly keyword: string; readonly operand: unknown; readonly holds: T };

const predicatesByType = {
  null: (value) => value === null,
  boolean: (value) => typeof value === "boolean",
  string: (value) => typeof value === "string",
  number: numeric,
  integer: isJSONInteger,
  array: Array.isArray,
  object: isJSONObject,
} satisfies Record<(typeof profile.schema.types)[number], Predicate>;

function typePredicate(type: unknown): Predicate {
  const name = profile.schema.types.find((known) => known === type);
  if (!name) throw new Error(`type must be one of ${profile.schema.types.join(", ")}`);
  return predicatesByType[name];
}

function distinct(items: JSONValue[]): boolean {
  const seen = new Set<string | undefined>();
  for (const item of items) {
    const key = jsonEqualityKey(item);
    if (seen.has(key)) return false;
    seen.add(key);
  }
  return true;
}

export function runeCount(text: string): number {
  let count = 0;
  for (const _ of text) count++;
  return count;
}

interface SchemaNode {
  same: number[];
  descend: number[];
  local: number;
  unique: boolean;
  checks: Rule<Predicate>[];
  conditions: Rule<Condition>[];
  fields: Map<string, number>;
  patterned: Map<RegExp, number>;
  additional?: number;
  items?: number;
}

function everyMember(
  { fields, patterned, additional, items }: SchemaNode,
  value: JSONValue,
  accept: (target: number, item: JSONValue, key: string | number) => boolean,
): boolean {
  if (Array.isArray(value)) return items === undefined || value.every((item, index) => accept(items, item, index));
  if (!isJSONObject(value) || (fields.size === 0 && patterned.size === 0 && additional === undefined)) return true;
  for (const name in value) {
    const item = value[name]!;
    const declared = fields.get(name);
    if (declared !== undefined && !accept(declared, item, name)) return false;
    let matched = declared !== undefined;
    for (const [pattern, target] of patterned) {
      if (!pattern.test(name)) continue;
      if (!accept(target, item, name)) return false;
      matched = true;
    }
    if (!matched && additional !== undefined && !accept(additional, item, name)) return false;
  }
  return true;
}

const equalityWork = "the work to compare values";
const maximumOperandText = 100;

function refusal(pointer: string, { keyword, operand }: Rule<unknown>): string {
  const place = pointer || "the value";
  if (keyword === "false") return `${place} is not allowed`;
  return `${place} does not satisfy ${JSON.stringify(keyword)}: ${stringifyJSON(operand).slice(0, maximumOperandText)}`;
}

function compileGraph(document: unknown) {
  const nodes: SchemaNode[] = [];
  const paths = new Map<string, number>();
  const references: { source: SchemaNode; path: string }[] = [];
  const patterns = new Map<string, RegExp>();
  function pattern(source: string) {
    let expression = patterns.get(source);
    if (!expression) {
      expression = compilePattern(source);
      patterns.set(source, expression);
    }
    return expression;
  }

  function visit(schema: unknown, path: string): number {
    const index = nodes.length;
    const node: SchemaNode = {
      same: [],
      descend: [],
      local: 1,
      unique: false,
      checks: [],
      conditions: [],
      fields: new Map(),
      patterned: new Map(),
    };
    nodes.push(node);
    paths.set(path, index);
    if (typeof schema === "boolean") {
      if (!schema) node.checks.push({ keyword: "false", operand: schema, holds: () => false });
      return index;
    }
    if (!isJSONObject(schema)) throw new Error("a schema must be an object or a boolean");
    const conditional = new Map<string, number>();
    for (const [key, field] of Object.entries(schema)) {
      const keyword = keywords.get(key);
      if (!keyword) throw new Error(`the schema keyword ${JSON.stringify(key)} is not supported`);
      const edge = "edge" in keyword ? keyword.edge : undefined;
      const children = "children" in keyword ? keyword.children : undefined;
      const annotation = "annotation" in keyword && keyword.annotation;
      const shape = "value" in keyword ? keyword.value : undefined;
      const childPath = path + "/" + pointerToken(key);
      const check = (holds: Predicate) => node.checks.push({ keyword: key, operand: field, holds });
      const condition = (holds: Condition) => node.conditions.push({ keyword: key, operand: field, holds });
      function child(value: unknown, suffix = "") {
        const target = visit(value, childPath + suffix);
        if (edge) node[edge].push(target);
        return target;
      }
      if (children === "map") {
        if (!isJSONObject(field)) throw new Error(`${key} must be an object whose members are schemas`);
        for (const [name, value] of Object.entries(field)) {
          const target = child(value, "/" + pointerToken(name));
          if (key === "properties") node.fields.set(name, target);
          else if (key === "patternProperties") node.patterned.set(pattern(name), target);
          else if (!annotation) unimplemented(key);
        }
      } else if (children === "array") {
        if (!Array.isArray(field) || field.length === 0)
          throw new Error(`${key} must be an array with at least one schema`);
        const branches = field.map((value, i) => child(value, "/" + i));
        condition(composition(key, branches));
      } else if (children === "schema") {
        const target = child(field);
        switch (key) {
          case "additionalProperties":
            node.additional = target;
            break;
          case "items":
            node.items = target;
            break;
          case "contains":
            check((value) => !Array.isArray(value) || value.some(predicates[target]!));
            break;
          case "propertyNames":
            check((value) => !isJSONObject(value) || Object.keys(value).every(predicates[target]!));
            break;
          case "not":
            condition((results) => !results.get(target));
            break;
          case "if":
          case "then":
          case "else":
            conditional.set(key, target);
            break;
          default:
            unimplemented(key);
        }
      } else if (children !== undefined) {
        unimplemented(children satisfies never);
      } else if (key === "$ref") {
        references.push({ source: node, path: decodeURIComponent(localReference(field).slice(1)) });
        if (references.length > PORTABLE_LIMITS.maxReferences)
          exceeded("the number of $ref", PORTABLE_LIMITS.maxReferences);
      } else if (annotation) {
        if (shape === "string" && typeof field !== "string") throw new Error(`${key} must be a string`);
        if (shape === "boolean" && typeof field !== "boolean") throw new Error(`${key} must be a boolean`);
        if (shape === "array" && !Array.isArray(field)) throw new Error(`${key} must be an array`);
        if (key === "$schema" && field !== profile.schema.dialect)
          throw new Error(`$schema must be ${profile.schema.dialect}`);
      } else check(constraint(node, key, field, pattern, shape));
    }
    const test = conditional.get("if");
    if (test !== undefined) {
      const holds: Condition = (results) => {
        const branch = conditional.get(results.get(test) ? "then" : "else");
        return branch === undefined || results.get(branch)!;
      };
      node.conditions.push({ keyword: "if", operand: schema.if, holds });
    }
    return index;
  }
  visit(document, "");
  for (const { source, path } of references) {
    const target = paths.get(path);
    if (target === undefined) throw new Error(`$ref "#${path}" points to no schema`);
    source.same.push(target);
    source.conditions.push({ keyword: "$ref", operand: "#" + path, holds: (results) => results.get(target)! });
  }

  const budget = schemaWork(nodes);
  const accepts = (target: number, item: JSONValue) => predicates[target]!(item);
  const local: Predicate[] = nodes.map((node) => (value) => {
    for (const { holds } of node.checks) if (!holds(value)) return false;
    return everyMember(node, value, accepts);
  });
  const predicates: Predicate[] = nodes.map((node, index) =>
    node.same.length ? (value) => evaluate(nodes, local, index, value) : local[index]!,
  );
  function explain(index: number, value: JSONValue, pointer: string): string {
    const node = nodes[index]!;
    const failed = node.checks.find(({ holds }) => !holds(value));
    if (failed) return refusal(pointer, failed);
    let inner: string | undefined;
    everyMember(node, value, (target, item, key) => {
      if (accepts(target, item)) return true;
      inner = explain(target, item, `${pointer}/${pointerToken(String(key))}`);
      return false;
    });
    if (inner !== undefined) return inner;
    const results = new Map(node.same.map((child) => [child, accepts(child, value)]));
    const broken = node.conditions.find(({ holds }) => !holds(results))!;
    const required = broken.keyword === "$ref" || broken.keyword === "allOf";
    const cause = required ? node.same.find((child) => !results.get(child)) : undefined;
    return cause === undefined ? refusal(pointer, broken) : explain(cause, value, pointer);
  }
  function matches({ value, size }: ReturnType<typeof captureValue>): boolean {
    if (budget.unique && size.equality > PORTABLE_LIMITS.maxEqualityWork)
      exceeded(equalityWork, PORTABLE_LIMITS.maxEqualityWork);
    if (budget.work[size.depth]! > PORTABLE_LIMITS.maxValidationWork / (size.nodes + size.keys))
      exceeded("the work to validate a value", PORTABLE_LIMITS.maxValidationWork);
    return predicates[0]!(value);
  }
  return {
    acceptsNull: () => matches(captureValue(null)),
    admit(source: unknown): JSONValue {
      const captured = captureValue(source);
      if (!matches(captured)) throw new SchemaMismatch(explain(0, captured.value, ""));
      return captured.value;
    },
  };
}

function evaluate(nodes: SchemaNode[], local: Predicate[], root: number, value: JSONValue): boolean {
  const results = new Map<number, boolean>();
  const pending = [root];
  while (pending.length) {
    const current = pending.pop()!;
    if (results.has(current)) continue;
    const node = nodes[current]!;
    if (node.same.some((child) => !results.has(child))) {
      pending.push(current, ...node.same);
      continue;
    }
    results.set(current, local[current]!(value) && node.conditions.every(({ holds }) => holds(results)));
  }
  return results.get(root)!;
}

function composition(key: string, branches: number[]): Condition {
  switch (key) {
    case "allOf":
      return (results) => branches.every((i) => results.get(i));
    case "anyOf":
      return (results) => branches.some((i) => results.get(i));
    case "oneOf":
      return (results) => {
        let found = false;
        for (const index of branches) {
          if (!results.get(index)) continue;
          if (found) return false;
          found = true;
        }
        return found;
      };
    default:
      return unimplemented(key);
  }
}

function constraint(
  node: SchemaNode,
  key: string,
  field: unknown,
  pattern: (source: string) => RegExp,
  shape: string | undefined,
): Predicate {
  if (shape === "number" || shape === "positive-number") {
    if (!numeric(field)) throw new Error(`${key} must be a number`);
    if (shape === "positive-number" && compareJSONNumbers(field, 0) <= 0) throw new Error(`${key} must be positive`);
    switch (key) {
      case "minimum":
        return (value) => !numeric(value) || compareJSONNumbers(value, field) >= 0;
      case "maximum":
        return (value) => !numeric(value) || compareJSONNumbers(value, field) <= 0;
      case "exclusiveMinimum":
        return (value) => !numeric(value) || compareJSONNumbers(value, field) > 0;
      case "exclusiveMaximum":
        return (value) => !numeric(value) || compareJSONNumbers(value, field) < 0;
      case "multipleOf":
        return (value) => !numeric(value) || multipleOf(value, field);
    }
  }
  if (shape === "size") {
    const bound = sizeConstraint(key, field);
    switch (key) {
      case "minLength":
        return (value) => typeof value !== "string" || runeCount(value) >= bound;
      case "maxLength":
        return (value) => typeof value !== "string" || runeCount(value) <= bound;
      case "minItems":
        return (value) => !Array.isArray(value) || value.length >= bound;
      case "maxItems":
        return (value) => !Array.isArray(value) || value.length <= bound;
      case "minProperties":
        return (value) => !isJSONObject(value) || Object.keys(value).length >= bound;
      case "maxProperties":
        return (value) => !isJSONObject(value) || Object.keys(value).length <= bound;
    }
  }
  switch (key) {
    case "type": {
      const types = Array.isArray(field) ? field : [field];
      if (!types.length || new Set(types).size !== types.length)
        throw new Error("type must name one or more types, each of them once");
      const checks = types.map(typePredicate);
      return checks.length === 1 ? checks[0]! : (value) => checks.some((accepts) => accepts(value));
    }
    case "enum": {
      if (!Array.isArray(field) || !field.length) throw new Error("enum must be an array with at least one value");
      const weight = captureValue(field).size.weight - 1;
      if ((field.length - 1) * weight > PORTABLE_LIMITS.maxEqualityWork)
        exceeded(equalityWork, PORTABLE_LIMITS.maxEqualityWork);
      node.local += weight;
      const members = new Set(field.map(jsonEqualityKey));
      return (value) => members.has(jsonEqualityKey(value));
    }
    case "const": {
      node.local += captureValue(field).size.weight;
      const literal = jsonEqualityKey(field);
      return (value) => jsonEqualityKey(value) === literal;
    }
    case "pattern": {
      if (typeof field !== "string") throw new Error("pattern must be a string");
      const expression = pattern(field);
      return (value) => typeof value !== "string" || expression.test(value);
    }
    case "format":
      return compileFormat(field);
    case "uniqueItems":
      if (typeof field !== "boolean") throw new Error("uniqueItems must be a boolean");
      node.unique = field;
      return (value) => !field || !Array.isArray(value) || distinct(value);
    case "required":
      if (
        !Array.isArray(field) ||
        field.some((name) => typeof name !== "string") ||
        new Set(field).size !== field.length
      )
        throw new Error("required must be an array of different member names");
      return (value) => !isJSONObject(value) || field.every((name) => Object.hasOwn(value, name));
    default:
      return unimplemented(key);
  }
}

/** The returned function checks a value and returns a copy of it. */
export function compileSchema(source: unknown): (value: unknown) => JSONValue {
  return compileGraph(captureDescriptor(source)).admit;
}

export class MethodSchemas {
  readonly #rules = new Map<string, ReturnType<typeof compileGraph>>();

  compile(document: unknown) {
    const key = canonicalJSON(document);
    let rule = this.#rules.get(key);
    if (!rule) {
      rule = compileGraph(document);
      this.#rules.set(key, rule);
    }
    return rule;
  }
}

function schemaWork(nodes: SchemaNode[]): { work: Uint32Array; unique: boolean } {
  const state = new Uint8Array(nodes.length);
  const expansion = new Uint32Array(nodes.length);
  const depths = new Uint32Array(nodes.length);
  const order: number[] = [];
  function expand(index: number): void {
    if (state[index] === 1) throw new Error("the schema refers to itself without going deeper into the value");
    if (state[index] === 2) return;
    state[index] = 1;
    expansion[index] = depths[index] = 1;
    for (const child of nodes[index]!.same) {
      expand(child);
      expansion[index] = expansion[index]! + expansion[child]!;
      depths[index] = Math.max(depths[index]!, 1 + depths[child]!);
      if (expansion[index]! > PORTABLE_LIMITS.maxReferenceWork)
        exceeded("the number of schemas for one value", PORTABLE_LIMITS.maxReferenceWork);
      if (depths[index]! > PORTABLE_LIMITS.maxReferenceDepth)
        exceeded("the depth of schemas for one value", PORTABLE_LIMITS.maxReferenceDepth);
    }
    state[index] = 2;
    order.push(index);
  }
  for (let index = 0; index < nodes.length; index++) expand(index);
  const work = new Uint32Array(PORTABLE_LIMITS.maxJSONDepth + 1);
  let previous = new Uint32Array(nodes.length);
  let current = new Uint32Array(nodes.length);
  for (let depth = 0; depth < work.length; depth++) {
    let stable = true;
    for (const index of order) {
      let cost = nodes[index]!.local;
      for (const child of nodes[index]!.same)
        cost = Math.min(PORTABLE_LIMITS.maxValidationWork + 1, cost + current[child]!);
      for (const child of nodes[index]!.descend)
        cost = Math.min(PORTABLE_LIMITS.maxValidationWork + 1, cost + previous[child]!);
      current[index] = cost;
      if (cost !== previous[index]) stable = false;
    }
    if (stable) {
      work.fill(current[0]!, depth);
      break;
    }
    work[depth] = current[0]!;
    [previous, current] = [current, previous];
  }
  let unique = false;
  const visited = new Set<number>();
  const queue = [0];
  while (queue.length > 0) {
    const index = queue.pop()!;
    if (visited.has(index)) continue;
    visited.add(index);
    const node = nodes[index]!;
    unique ||= node.unique;
    queue.push(...node.same, ...node.descend);
  }
  return { work, unique };
}
