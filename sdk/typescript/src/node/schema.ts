import { Decimal } from "decimal.js";
import { compilePattern } from "./pattern.js";
import { compileFormat } from "./format.js";
import { PROFILE } from "./profile.generated.js";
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

type GeneratedKeyword = (typeof PROFILE.schema.keywords)[number][1];
type KeywordField<Name extends string> = Extract<GeneratedKeyword, Readonly<Record<Name, unknown>>>[Name];

interface Keyword {
  readonly children?: KeywordField<"children">;
  readonly edge?: KeywordField<"edge">;
  readonly value?: KeywordField<"value">;
  readonly annotation?: KeywordField<"annotation">;
}

const KEYWORDS = new Map<string, Keyword>(PROFILE.schema.keywords);

function pointerToken(key: string): string {
  return key.replaceAll("~", "~0").replaceAll("/", "~1");
}
function localReference(value: unknown): string {
  if (typeof value !== "string" || (value !== "#" && !value.startsWith("#/"))) {
    throw new Error('$ref must be "#" or start with "#/"');
  }
  return value;
}
function sizeConstraint(key: string, field: unknown): number {
  if (
    !numeric(field) ||
    !isJSONInteger(field) ||
    compareJSONNumbers(field, 0) < 0 ||
    compareJSONNumbers(field, PORTABLE_LIMITS.maxSizeConstraint) > 0
  ) {
    throw new Error(`${key} must be an integer from 0 to ${PORTABLE_LIMITS.maxSizeConstraint}`);
  }
  return Number(jsonNumberLiteral(field));
}
function unimplemented(key: string): never {
  throw new Error(`the SDK does not implement the schema keyword ${key}`);
}

type Predicate = (value: JSONValue) => boolean;
type Rule = { readonly keyword: string; readonly operand: unknown };
type Failure = Rule | { readonly member: string | number; readonly failure: Failure };
type Check = (value: JSONValue) => Failure | undefined;
type Failures = ReadonlyMap<number, Failure | undefined>;
type Condition = (failures: Failures) => Failure | undefined;

const PREDICATES_BY_TYPE = {
  null: (value) => value === null,
  boolean: (value) => typeof value === "boolean",
  string: (value) => typeof value === "string",
  number: numeric,
  integer: isJSONInteger,
  array: Array.isArray,
  object: isJSONObject,
} satisfies Record<(typeof PROFILE.schema.types)[number], Predicate>;

function typePredicate(type: unknown): Predicate {
  const name = PROFILE.schema.types.find((known) => known === type);
  if (!name) throw new Error(`type must be one of ${PROFILE.schema.types.join(", ")}`);
  return PREDICATES_BY_TYPE[name];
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
  for (const _ of text) {
    count++;
  }
  return count;
}

interface SchemaNode {
  same: number[];
  descend: number[];
  local: number;
  unique: boolean;
  checks: { readonly rule: Rule; readonly holds: Predicate }[];
  conditions: Condition[];
  fields: Map<string, number>;
  patterned: Map<RegExp, number>;
  branches: Map<string, number>;
  additional?: number;
  items?: number;
}

function memberSchemas({ fields, patterned, additional }: SchemaNode, name: string): number[] {
  const targets: number[] = [];
  const declared = fields.get(name);
  if (declared !== undefined) targets.push(declared);
  for (const [pattern, target] of patterned) {
    if (pattern.test(name)) targets.push(target);
  }
  if (targets.length === 0 && additional !== undefined) targets.push(additional);
  return targets;
}

function memberFailure(
  node: SchemaNode,
  value: JSONValue,
  failureOf: (target: number, item: JSONValue) => Failure | undefined,
): Failure | undefined {
  if (Array.isArray(value)) {
    if (node.items === undefined) return undefined;
    for (let index = 0; index < value.length; index++) {
      const failure = failureOf(node.items, value[index]!);
      if (failure) return { member: index, failure };
    }
  } else if (isJSONObject(value)) {
    for (const name in value) {
      for (const target of memberSchemas(node, name)) {
        const failure = failureOf(target, value[name]!);
        if (failure) return { member: name, failure };
      }
    }
  }
  return undefined;
}

const EQUALITY_WORK = "the work to compare values";
const MAX_OPERAND_TEXT = 100;
const NOTHING_ALLOWED: Rule = { keyword: "false", operand: false };

function describe(failure: Failure): string {
  let place = "";
  while ("member" in failure) {
    place += "/" + pointerToken(String(failure.member));
    failure = failure.failure;
  }
  place ||= "the value";
  if (failure === NOTHING_ALLOWED) return `${place} is not allowed`;
  const operand = stringifyJSON(failure.operand).slice(0, MAX_OPERAND_TEXT);
  return `${place} does not satisfy ${JSON.stringify(failure.keyword)}: ${operand}`;
}

const requires =
  (target: number): Condition =>
  (failures) =>
    failures.get(target);

const satisfies =
  (rule: Rule, holds: (failures: Failures) => boolean): Condition =>
  (failures) =>
    holds(failures) ? undefined : rule;

type FailureOf = (target: number, value: JSONValue) => Failure | undefined;

class SchemaGraph {
  readonly nodes: SchemaNode[] = [];
  readonly #failureOf: FailureOf;
  readonly #paths = new Map<string, number>();
  readonly #references: { readonly source: SchemaNode; readonly path: string }[] = [];
  readonly #patterns = new Map<string, RegExp>();

  constructor(document: unknown, failureOf: FailureOf) {
    this.#failureOf = failureOf;
    this.#visit(document, "");
    this.#resolveReferences();
  }

  #visit(schema: unknown, path: string): number {
    const index = this.nodes.length;
    const node: SchemaNode = {
      same: [],
      descend: [],
      local: 1,
      unique: false,
      checks: [],
      conditions: [],
      fields: new Map(),
      patterned: new Map(),
      branches: new Map(),
    };
    this.nodes.push(node);
    this.#paths.set(path, index);
    if (typeof schema === "boolean") {
      if (!schema) node.checks.push({ rule: NOTHING_ALLOWED, holds: () => false });
      return index;
    }
    if (!isJSONObject(schema)) throw new Error("a schema must be an object or a boolean");
    for (const [keyword, operand] of Object.entries(schema)) {
      this.#visitKeyword(node, { keyword, operand }, path + "/" + pointerToken(keyword));
    }
    const test = node.branches.get("if");
    if (test !== undefined) {
      node.conditions.push((failures) => {
        const branch = node.branches.get(failures.get(test) ? "else" : "then");
        return branch === undefined ? undefined : failures.get(branch);
      });
    }
    return index;
  }

  #visitKeyword(node: SchemaNode, rule: Rule, path: string): void {
    const keyword = KEYWORDS.get(rule.keyword);
    if (!keyword) throw new Error(`the schema keyword ${JSON.stringify(rule.keyword)} is not supported`);
    switch (keyword.children) {
      case "map":
        return this.#visitMap(node, rule, path, keyword);
      case "array":
        return this.#visitArray(node, rule, path, keyword);
      case "schema":
        return this.#visitSchema(node, rule, path, keyword);
      case undefined:
        break;
      default:
        unimplemented(keyword.children satisfies never);
    }
    if (rule.keyword === "$ref") {
      this.#addReference(node, rule.operand);
    } else if (keyword.annotation) {
      checkAnnotation(rule, keyword.value);
    } else {
      node.checks.push({ rule, holds: this.#predicate(node, rule, keyword.value) });
    }
  }

  #visitChild(node: SchemaNode, schema: unknown, path: string, { edge }: Keyword): number {
    const target = this.#visit(schema, path);
    if (edge) node[edge].push(target);
    return target;
  }

  #visitMap(node: SchemaNode, { keyword, operand }: Rule, path: string, declared: Keyword): void {
    if (!isJSONObject(operand)) throw new Error(`${keyword} must be an object whose members are schemas`);
    for (const [name, schema] of Object.entries(operand)) {
      const target = this.#visitChild(node, schema, path + "/" + pointerToken(name), declared);
      if (keyword === "properties") {
        node.fields.set(name, target);
      } else if (keyword === "patternProperties") {
        node.patterned.set(this.#pattern(name), target);
      } else if (!declared.annotation) {
        unimplemented(keyword);
      }
    }
  }

  #visitArray(node: SchemaNode, rule: Rule, path: string, declared: Keyword): void {
    const { keyword, operand } = rule;
    if (!Array.isArray(operand) || operand.length === 0) {
      throw new Error(`${keyword} must be an array with at least one schema`);
    }
    const branches = operand.map((schema, index) => this.#visitChild(node, schema, path + "/" + index, declared));
    switch (keyword) {
      case "allOf":
        node.conditions.push(...branches.map(requires));
        break;
      case "anyOf":
        node.conditions.push(satisfies(rule, (failures) => branches.some((branch) => !failures.get(branch))));
        break;
      case "oneOf":
        node.conditions.push(
          satisfies(rule, (failures) => branches.filter((branch) => !failures.get(branch)).length === 1),
        );
        break;
      default:
        unimplemented(keyword);
    }
  }

  #visitSchema(node: SchemaNode, rule: Rule, path: string, declared: Keyword): void {
    const target = this.#visitChild(node, rule.operand, path, declared);
    const accepts = (value: JSONValue) => !this.#failureOf(target, value);
    switch (rule.keyword) {
      case "additionalProperties":
        node.additional = target;
        break;
      case "items":
        node.items = target;
        break;
      case "contains":
        node.checks.push({ rule, holds: (value) => !Array.isArray(value) || value.some(accepts) });
        break;
      case "propertyNames":
        node.checks.push({ rule, holds: (value) => !isJSONObject(value) || Object.keys(value).every(accepts) });
        break;
      case "not":
        node.conditions.push(satisfies(rule, (failures) => failures.get(target) !== undefined));
        break;
      case "if":
      case "then":
      case "else":
        node.branches.set(rule.keyword, target);
        break;
      default:
        unimplemented(rule.keyword);
    }
  }

  #addReference(source: SchemaNode, reference: unknown): void {
    this.#references.push({ source, path: decodeURIComponent(localReference(reference).slice(1)) });
    if (this.#references.length > PORTABLE_LIMITS.maxReferences) {
      exceeded("the number of $ref", PORTABLE_LIMITS.maxReferences);
    }
  }

  #resolveReferences(): void {
    for (const { source, path } of this.#references) {
      const target = this.#paths.get(path);
      if (target === undefined) throw new Error(`$ref "#${path}" points to no schema`);
      source.same.push(target);
      source.conditions.push(requires(target));
    }
  }

  #pattern(source: string): RegExp {
    let expression = this.#patterns.get(source);
    if (!expression) {
      expression = compilePattern(source);
      this.#patterns.set(source, expression);
    }
    return expression;
  }

  #predicate(node: SchemaNode, { keyword, operand }: Rule, shape: Keyword["value"]): Predicate {
    if (shape === "number" || shape === "positive-number") return numberPredicate(keyword, operand, shape);
    if (shape === "size") return sizePredicate(keyword, operand);
    switch (keyword) {
      case "type":
        return typesPredicate(operand);
      case "enum": {
        const { members, weight } = enumMembers(operand);
        node.local += weight;
        const keys = new Set(members.map(jsonEqualityKey));
        return (value) => keys.has(jsonEqualityKey(value));
      }
      case "const": {
        node.local += captureValue(operand).size.weight;
        const literal = jsonEqualityKey(operand);
        return (value) => jsonEqualityKey(value) === literal;
      }
      case "pattern": {
        if (typeof operand !== "string") throw new Error("pattern must be a string");
        const expression = this.#pattern(operand);
        return (value) => typeof value !== "string" || expression.test(value);
      }
      case "format":
        return compileFormat(operand);
      case "uniqueItems":
        if (typeof operand !== "boolean") throw new Error("uniqueItems must be a boolean");
        node.unique = operand;
        return (value) => !operand || !Array.isArray(value) || distinct(value);
      case "required":
        return requiredPredicate(operand);
      default:
        return unimplemented(keyword);
    }
  }
}

function compileGraph(document: unknown): CompiledSchema {
  const { nodes } = new SchemaGraph(document, failureOf);
  const work = workByDepth(nodes, expansionOrder(nodes));
  const unique = comparesItems(nodes);
  const local: Check[] = nodes.map((node) => (value) => {
    for (const { rule, holds } of node.checks) {
      if (!holds(value)) return rule;
    }
    return node.descend.length > 0 ? memberFailure(node, value, failureOf) : undefined;
  });
  const complete: Check[] = nodes.map((node, index) =>
    node.same.length ? (value) => evaluate(nodes, local, index, value) : local[index]!,
  );
  function failureOf(target: number, value: JSONValue): Failure | undefined {
    return complete[target]!(value);
  }
  function validate({ value, size }: ReturnType<typeof captureValue>): Failure | undefined {
    if (unique && size.equality > PORTABLE_LIMITS.maxEqualityWork) {
      exceeded(EQUALITY_WORK, PORTABLE_LIMITS.maxEqualityWork);
    }
    if (work[size.depth]! > PORTABLE_LIMITS.maxValidationWork / (size.nodes + size.keys)) {
      exceeded("the work to validate a value", PORTABLE_LIMITS.maxValidationWork);
    }
    return failureOf(0, value);
  }
  return {
    acceptsNull: () => !validate(captureValue(null)),
    admit(source) {
      const captured = captureValue(source);
      const failure = validate(captured);
      if (failure) throw new SchemaMismatch(describe(failure));
      return captured.value;
    },
  };
}

function evaluate(nodes: SchemaNode[], local: Check[], root: number, value: JSONValue): Failure | undefined {
  const failures = new Map<number, Failure | undefined>();
  const pending = [root];
  while (pending.length) {
    const current = pending.pop()!;
    if (failures.has(current)) continue;
    const node = nodes[current]!;
    if (node.same.some((child) => !failures.has(child))) {
      pending.push(current, ...node.same);
      continue;
    }
    let failure = local[current]!(value);
    for (const condition of node.conditions) {
      failure ??= condition(failures);
    }
    failures.set(current, failure);
  }
  return failures.get(root);
}

function checkAnnotation({ keyword, operand }: Rule, shape: Keyword["value"]): void {
  if (shape === "string" && typeof operand !== "string") throw new Error(`${keyword} must be a string`);
  if (shape === "boolean" && typeof operand !== "boolean") throw new Error(`${keyword} must be a boolean`);
  if (shape === "array" && !Array.isArray(operand)) throw new Error(`${keyword} must be an array`);
  if (keyword === "$schema" && operand !== PROFILE.schema.dialect) {
    throw new Error(`$schema must be ${PROFILE.schema.dialect}`);
  }
}

function numberPredicate(keyword: string, operand: unknown, shape: "number" | "positive-number"): Predicate {
  if (!numeric(operand)) throw new Error(`${keyword} must be a number`);
  if (shape === "positive-number" && compareJSONNumbers(operand, 0) <= 0) {
    throw new Error(`${keyword} must be positive`);
  }
  switch (keyword) {
    case "minimum":
      return (value) => !numeric(value) || compareJSONNumbers(value, operand) >= 0;
    case "maximum":
      return (value) => !numeric(value) || compareJSONNumbers(value, operand) <= 0;
    case "exclusiveMinimum":
      return (value) => !numeric(value) || compareJSONNumbers(value, operand) > 0;
    case "exclusiveMaximum":
      return (value) => !numeric(value) || compareJSONNumbers(value, operand) < 0;
    case "multipleOf":
      return (value) => !numeric(value) || multipleOf(value, operand);
    default:
      return unimplemented(keyword);
  }
}

function sizePredicate(keyword: string, operand: unknown): Predicate {
  const bound = sizeConstraint(keyword, operand);
  switch (keyword) {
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
    default:
      return unimplemented(keyword);
  }
}

function typesPredicate(operand: unknown): Predicate {
  const types = Array.isArray(operand) ? operand : [operand];
  if (!types.length || new Set(types).size !== types.length) {
    throw new Error("type must name one or more types, each of them once");
  }
  const checks = types.map(typePredicate);
  return checks.length === 1 ? checks[0]! : (value) => checks.some((accepts) => accepts(value));
}

function enumMembers(operand: unknown): { members: unknown[]; weight: number } {
  if (!Array.isArray(operand) || !operand.length) throw new Error("enum must be an array with at least one value");
  const weight = captureValue(operand).size.weight - 1;
  if ((operand.length - 1) * weight > PORTABLE_LIMITS.maxEqualityWork) {
    exceeded(EQUALITY_WORK, PORTABLE_LIMITS.maxEqualityWork);
  }
  return { members: operand, weight };
}

function requiredPredicate(operand: unknown): Predicate {
  if (
    !Array.isArray(operand) ||
    operand.some((name) => typeof name !== "string") ||
    new Set(operand).size !== operand.length
  ) {
    throw new Error("required must be an array of different member names");
  }
  return (value) => !isJSONObject(value) || operand.every((name) => Object.hasOwn(value, name));
}

interface CompiledSchema {
  acceptsNull(): boolean;
  /** Checks a value and returns a copy of it. */
  admit(value: unknown): JSONValue;
}

/** The returned function checks a value and returns a copy of it. */
export function compileSchema(source: unknown): (value: unknown) => JSONValue {
  return compileGraph(captureDescriptor(source)).admit;
}

export class MethodSchemas {
  readonly #compiled = new Map<string, CompiledSchema>();

  compile(document: unknown): CompiledSchema {
    const key = canonicalJSON(document);
    let schema = this.#compiled.get(key);
    if (!schema) {
      schema = compileGraph(document);
      this.#compiled.set(key, schema);
    }
    return schema;
  }
}

/** Puts every schema after the schemas that it applies to the same value. */
function expansionOrder(nodes: SchemaNode[]): number[] {
  const states = new Map<number, "visiting" | "visited">();
  const expansion = new Uint32Array(nodes.length);
  const depths = new Uint32Array(nodes.length);
  const order: number[] = [];
  function expand(index: number): void {
    const state = states.get(index);
    if (state === "visiting") throw new Error("the schema refers to itself without going deeper into the value");
    if (state === "visited") return;
    states.set(index, "visiting");
    expansion[index] = depths[index] = 1;
    for (const child of nodes[index]!.same) {
      expand(child);
      expansion[index] = expansion[index]! + expansion[child]!;
      depths[index] = Math.max(depths[index]!, 1 + depths[child]!);
      if (expansion[index]! > PORTABLE_LIMITS.maxReferenceWork) {
        exceeded("the number of schemas for one value", PORTABLE_LIMITS.maxReferenceWork);
      }
      if (depths[index]! > PORTABLE_LIMITS.maxReferenceDepth) {
        exceeded("the depth of schemas for one value", PORTABLE_LIMITS.maxReferenceDepth);
      }
    }
    states.set(index, "visited");
    order.push(index);
  }
  for (let index = 0; index < nodes.length; index++) {
    expand(index);
  }
  return order;
}

function workByDepth(nodes: SchemaNode[], order: number[]): Uint32Array {
  const work = new Uint32Array(PORTABLE_LIMITS.maxJSONDepth + 1);
  let previous = new Uint32Array(nodes.length);
  let current = new Uint32Array(nodes.length);
  for (let depth = 0; depth < work.length; depth++) {
    let stable = true;
    for (const index of order) {
      let cost = nodes[index]!.local;
      for (const child of nodes[index]!.same) {
        cost = Math.min(PORTABLE_LIMITS.maxValidationWork + 1, cost + current[child]!);
      }
      for (const child of nodes[index]!.descend) {
        cost = Math.min(PORTABLE_LIMITS.maxValidationWork + 1, cost + previous[child]!);
      }
      current[index] = cost;
      if (cost !== previous[index]) stable = false;
    }
    if (stable) return work.fill(current[0]!, depth);
    work[depth] = current[0]!;
    [previous, current] = [current, previous];
  }
  return work;
}

function comparesItems(nodes: SchemaNode[]): boolean {
  const visited = new Set<number>();
  const queue = [0];
  while (queue.length > 0) {
    const index = queue.pop()!;
    if (visited.has(index)) continue;
    visited.add(index);
    const node = nodes[index]!;
    if (node.unique) return true;
    queue.push(...node.same, ...node.descend);
  }
  return false;
}
