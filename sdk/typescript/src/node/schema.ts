import { Decimal } from "decimal.js";
import { compilePattern } from "./pattern.js";
import { compileFormat } from "./format.js";
import profile from "./profile.generated.json" with { type: "json" };
import {
  isJSONNumber as numeric,
  canonicalJSON,
  isJSONObject,
  jsonEqualityKey,
  isJSONInteger,
  compareJSONNumbers,
  jsonNumberLiteral,
  type JSONNumber,
  type JSONValue,
} from "../json.js";
import { captureDescriptor, captureValue, exceeded, PORTABLE_LIMITS } from "./limits.js";

export class SchemaMismatch extends Error {
  constructor() {
    super("plugin: value does not satisfy its schema");
    this.name = "SchemaMismatch";
  }
}

const maximumNumberMagnitude = PORTABLE_LIMITS.maxAbsExponent + PORTABLE_LIMITS.maxNumberBytes;
// The admitted profile bounds every coefficient and exponent before arithmetic.
// A private constructor keeps unrelated Decimal configuration from changing a verdict.
const ProfileDecimal = Decimal.clone({
  precision: 2 * maximumNumberMagnitude + 1,
  minE: -maximumNumberMagnitude,
  maxE: maximumNumberMagnitude,
  rounding: Decimal.ROUND_DOWN,
  modulo: Decimal.ROUND_DOWN,
});

function multipleOf(value: JSONNumber, divisor: JSONNumber): boolean {
  return new ProfileDecimal(jsonNumberLiteral(value)).mod(jsonNumberLiteral(divisor)).isZero();
}

const schemaChildren = ["map", "schema", "array"] as const;
const schemaEdges = ["same", "descend"] as const;

interface SchemaKeyword {
  children?: (typeof schemaChildren)[number];
  edge?: (typeof schemaEdges)[number];
  value?: string;
  annotation?: boolean;
}

function member<T extends string>(vocabulary: readonly T[], value: unknown): value is T | undefined {
  return value === undefined || vocabulary.some((known) => known === value);
}

// The Go profile owns keyword topology. A traversal kind this interpreter does
// not know must stop the SDK from loading, never become an ignored keyword.
function admitKeywords(
  declared: Readonly<Record<string, Readonly<Record<string, unknown>>>>,
): Readonly<Record<string, SchemaKeyword>> {
  const admitted: Record<string, SchemaKeyword> = Object.create(null);
  for (const [name, keyword] of Object.entries(declared)) {
    const { children, edge, value, annotation } = keyword;
    if (
      !member(schemaChildren, children) ||
      !member(schemaEdges, edge) ||
      (value !== undefined && typeof value !== "string") ||
      (annotation !== undefined && typeof annotation !== "boolean")
    )
      throw new Error(`portable: unsupported profile keyword ${name}`);
    admitted[name] = Object.freeze({ children, edge, value, annotation });
  }
  return Object.freeze(admitted);
}

const keywords = admitKeywords(profile.schema.keywords);

function pointerToken(key: string): string {
  return key.replaceAll("~", "~0").replaceAll("/", "~1");
}
function localReference(value: unknown): string {
  if (typeof value !== "string" || (value !== "#" && !value.startsWith("#/")))
    throw new Error("portable: schema references must be local JSON pointers");
  return value;
}
function sizeConstraint(field: unknown): number {
  if (
    !numeric(field) ||
    !isJSONInteger(field) ||
    compareJSONNumbers(field, 0) < 0 ||
    compareJSONNumbers(field, PORTABLE_LIMITS.maxSizeConstraint) > 0
  )
    throw new Error("plugin: schema size constraint is invalid");
  return Number(jsonNumberLiteral(field));
}

type Predicate = (value: JSONValue) => boolean;
type Verdicts = ReadonlyMap<number, boolean>;
type Condition = (results: Verdicts) => boolean;

function typePredicate(type: string): Predicate {
  switch (type) {
    case "null":
      return (value) => value === null;
    case "boolean":
      return (value) => typeof value === "boolean";
    case "string":
      return (value) => typeof value === "string";
    case "number":
      return numeric;
    case "integer":
      return isJSONInteger;
    case "array":
      return Array.isArray;
    case "object":
      return isJSONObject;
    default:
      throw new Error("portable: unsupported schema type " + type);
  }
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

function runeCount(text: string): number {
  let count = 0;
  for (const _ of text) count++;
  return count;
}

interface SchemaNode {
  same: number[];
  descend: number[];
  local: number;
  unique: boolean;
  checks: Predicate[];
  conditions: Condition[];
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
    const node: SchemaNode = { same: [], descend: [], local: 1, unique: false, checks: [], conditions: [] };
    nodes.push(node);
    paths.set(path, index);
    if (typeof schema === "boolean") {
      if (!schema) node.checks.push(() => false);
      return index;
    }
    if (!isJSONObject(schema)) throw new Error("portable: schema must be an object or boolean");
    const fields = new Map<string, Predicate>();
    const patterned = new Map<RegExp, Predicate>();
    let additional: Predicate | undefined;
    const conditional = new Map<string, number>();
    for (const [key, field] of Object.entries(schema)) {
      const keyword = keywords[key];
      if (!keyword) throw new Error(`plugin: unsupported schema keyword ${key}`);
      const edge = keyword.edge;
      const childPath = path + "/" + pointerToken(key);
      function child(value: unknown, suffix = "") {
        const target = visit(value, childPath + suffix);
        if (edge) node[edge].push(target);
        return target;
      }
      if (keyword.children === "map") {
        if (!isJSONObject(field)) throw new Error("portable: schema map must be an object");
        for (const [name, value] of Object.entries(field)) {
          const target = child(value, "/" + pointerToken(name));
          if (key === "properties") fields.set(name, (item) => predicates[target]!(item));
          else if (key === "patternProperties") patterned.set(pattern(name), (item) => predicates[target]!(item));
          else if (!keyword.annotation) throw new Error("portable: unsupported schema map " + key);
        }
      } else if (keyword.children === "array") {
        if (!Array.isArray(field) || field.length === 0)
          throw new Error("portable: schema composition requires a nonempty array");
        const branches = field.map((value, i) => child(value, "/" + i));
        node.conditions.push(composition(key, branches));
      } else if (keyword.children === "schema") {
        const target = child(field);
        switch (key) {
          case "additionalProperties":
            additional = (item) => predicates[target]!(item);
            break;
          case "items":
            node.checks.push((value) => !Array.isArray(value) || value.every(predicates[target]!));
            break;
          case "contains":
            node.checks.push((value) => !Array.isArray(value) || value.some(predicates[target]!));
            break;
          case "propertyNames":
            node.checks.push((value) => !isJSONObject(value) || Object.keys(value).every(predicates[target]!));
            break;
          case "not":
            node.conditions.push((results) => !results.get(target));
            break;
          case "if":
          case "then":
          case "else":
            conditional.set(key, target);
            break;
          default:
            throw new Error("portable: unsupported child schema " + key);
        }
      } else if (key === "$ref") {
        references.push({ source: node, path: decodeURIComponent(localReference(field).slice(1)) });
        if (references.length > PORTABLE_LIMITS.maxReferences)
          exceeded("schema references", PORTABLE_LIMITS.maxReferences);
      } else if (keyword.annotation) {
        if (keyword.value === "string" && typeof field !== "string")
          throw new Error("plugin: schema string constraint is invalid");
        if (keyword.value === "boolean" && typeof field !== "boolean")
          throw new Error("plugin: schema boolean constraint is invalid");
        if (keyword.value === "array" && !Array.isArray(field))
          throw new Error("plugin: schema annotation must be an array");
        if (key === "$schema" && field !== profile.schema.dialect)
          throw new Error("plugin: unsupported schema dialect");
      } else node.checks.push(constraint(node, key, field, pattern));
    }
    const test = conditional.get("if");
    if (test !== undefined) {
      node.conditions.push((results) => {
        const branch = conditional.get(results.get(test) ? "then" : "else");
        return branch === undefined || results.get(branch)!;
      });
    }
    if (fields.size || patterned.size || additional) node.checks.push(objectMembers(fields, patterned, additional));
    return index;
  }
  visit(document, "");
  for (const { source, path } of references) {
    const target = paths.get(path);
    if (target === undefined) throw new Error("portable: unresolved schema reference");
    source.same.push(target);
    source.conditions.push((results) => results.get(target)!);
  }

  const budget = schemaWork(nodes);
  const local: Predicate[] = nodes.map(({ checks }) =>
    checks.length === 1
      ? checks[0]!
      : (value) => {
          for (const check of checks) if (!check(value)) return false;
          return true;
        },
  );
  const predicates: Predicate[] = nodes.map((node, index) =>
    node.same.length ? (value) => evaluate(nodes, local, index, value) : local[index]!,
  );
  function matches({ value, size }: ReturnType<typeof captureValue>): boolean {
    if (budget.unique && size.equality > PORTABLE_LIMITS.maxEqualityWork)
      exceeded("schema equality work", PORTABLE_LIMITS.maxEqualityWork);
    if (budget.work[size.depth]! > PORTABLE_LIMITS.maxValidationWork / (size.nodes + size.keys))
      exceeded("schema validation work", PORTABLE_LIMITS.maxValidationWork);
    return predicates[0]!(value);
  }
  return {
    acceptsNull: () => matches(captureValue(null)),
    admit(source: unknown): JSONValue {
      const captured = captureValue(source);
      if (!matches(captured)) throw new SchemaMismatch();
      return captured.value;
    },
  };
}

// A schema chain and a JSON document can both reach their depth limits.
// Only descent into another value uses the call stack.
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
    results.set(current, local[current]!(value) && node.conditions.every((test) => test(results)));
  }
  return results.get(root)!;
}

function objectMembers(
  fields: Map<string, Predicate>,
  patterns: Map<RegExp, Predicate>,
  additional?: Predicate,
): Predicate {
  return (value) => {
    if (!isJSONObject(value)) return true;
    for (const name in value) {
      const item = value[name]!;
      const declared = fields.get(name);
      if (declared && !declared(item)) return false;
      let matched = !!declared;
      for (const [pattern, accepts] of patterns) {
        if (!pattern.test(name)) continue;
        if (!accepts(item)) return false;
        matched = true;
      }
      if (!matched && additional && !additional(item)) return false;
    }
    return true;
  };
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
      throw new Error("portable: unsupported composition " + key);
  }
}

function constraint(node: SchemaNode, key: string, field: unknown, pattern: (source: string) => RegExp): Predicate {
  const shape = keywords[key]!.value;
  if (shape === "number" || shape === "positive-number") {
    if (!numeric(field) || (shape === "positive-number" && compareJSONNumbers(field, 0) <= 0))
      throw new Error("plugin: numeric schema constraint is invalid");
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
    const bound = sizeConstraint(field);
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
      if (
        !types.length ||
        types.some((type) => typeof type !== "string" || !profile.schema.types.includes(type)) ||
        new Set(types).size !== types.length
      )
        throw new Error("plugin: schema type is invalid");
      const checks = types.map(typePredicate);
      return checks.length === 1 ? checks[0]! : (value) => checks.some((accepts) => accepts(value));
    }
    case "enum": {
      if (!Array.isArray(field) || !field.length) throw new Error("portable: enum requires a nonempty array");
      const weight = captureValue(field).size.weight - 1;
      if ((field.length - 1) * weight > PORTABLE_LIMITS.maxEqualityWork)
        exceeded("schema equality work", PORTABLE_LIMITS.maxEqualityWork);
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
      if (typeof field !== "string") throw new Error("plugin: schema string constraint is invalid");
      const expression = pattern(field);
      return (value) => typeof value !== "string" || expression.test(value);
    }
    case "format":
      return compileFormat(field);
    case "uniqueItems":
      if (typeof field !== "boolean") throw new Error("plugin: schema boolean constraint is invalid");
      node.unique = field;
      return (value) => !field || !Array.isArray(value) || distinct(value);
    case "required":
      if (
        !Array.isArray(field) ||
        field.some((name) => typeof name !== "string") ||
        new Set(field).size !== field.length
      )
        throw new Error("plugin: schema required members are invalid");
      return (value) => !isJSONObject(value) || field.every((name) => Object.hasOwn(value, name));
    default:
      throw new Error("portable: unsupported constraint " + key);
  }
}

/** Capture one bounded portable schema. The returned function admits and
 * copies each value under the same profile as a method input or result. */
export function compileSchema(source: unknown): (value: unknown) => JSONValue {
  return compileGraph(captureDescriptor(source)).admit;
}

// One capability has already captured all its schemas under a single budget.
// Only the compiled predicates survive construction, never the lookup table.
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

// This bound measures graph traversal without evaluating a predicate. The Go
// profile uses the same bound even when evaluation shares node verdicts.
function schemaWork(nodes: SchemaNode[]): { work: Uint32Array; unique: boolean } {
  const state = new Uint8Array(nodes.length);
  const expansion = new Uint32Array(nodes.length);
  const depths = new Uint32Array(nodes.length);
  const order: number[] = [];
  function expand(index: number): void {
    if (state[index] === 1)
      throw new Error("portable: schema reference or composition cycle does not consume instance depth");
    if (state[index] === 2) return;
    state[index] = 1;
    expansion[index] = depths[index] = 1;
    for (const child of nodes[index]!.same) {
      expand(child);
      expansion[index] = expansion[index]! + expansion[child]!;
      depths[index] = Math.max(depths[index]!, 1 + depths[child]!);
      if (expansion[index]! > PORTABLE_LIMITS.maxReferenceWork)
        exceeded("same-value schema expansion", PORTABLE_LIMITS.maxReferenceWork);
      if (depths[index]! > PORTABLE_LIMITS.maxReferenceDepth)
        exceeded("same-value schema depth", PORTABLE_LIMITS.maxReferenceDepth);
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
