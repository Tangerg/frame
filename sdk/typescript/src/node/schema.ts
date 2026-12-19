import { Decimal } from "decimal.js";
import { Validator, type CustomProperty, type Options, type Schema, type SchemaContext } from "jsonschema";
import { compilePattern } from "./pattern.js";
import { checkFormat, validateFormat } from "./format.js";
import profile from "./profile.generated.json" with { type: "json" };
import {
  isJSONNumber as numeric,
  isJSONObject,
  jsonEqualityKey,
  isJSONInteger,
  compareJSONNumbers,
  jsonNumberLiteral,
  type JSONNumber,
  type JSONValue,
} from "../json.js";
import { captureDescriptor, captureValue, exceeded, PORTABLE_LIMITS, type JSONSize } from "./limits.js";

type RecordValue = Record<string, unknown>;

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
interface Subschema {
  value: unknown;
  suffix: string;
  edge?: SchemaKeyword["edge"];
}
function* subschemas(key: string, field: unknown): Generator<Subschema> {
  const keyword = keywords[key];
  if (keyword?.children === "map") {
    if (!isJSONObject(field)) throw new Error("portable: schema map must be an object");
    for (const [name, value] of Object.entries(field))
      yield { value, suffix: "/" + pointerToken(name), edge: keyword.edge };
  } else if (keyword?.children === "schema") {
    yield { value: field, suffix: "", edge: keyword.edge };
  } else if (keyword?.children === "array") {
    if (!Array.isArray(field) || field.length === 0)
      throw new Error("portable: schema composition requires a nonempty array");
    for (const [index, value] of field.entries()) yield { value, suffix: "/" + index, edge: keyword.edge };
  }
}

function admitNumericConstraints(schema: RecordValue, key: string, field: unknown): void {
  const shape = keywords[key]!.value;
  if (
    (shape === "number" || shape === "positive-number") &&
    (!numeric(field) || (shape === "positive-number" && compareJSONNumbers(field, 0) <= 0))
  )
    throw new Error("plugin: numeric schema constraint is invalid");
  if (shape === "size") {
    if (
      !numeric(field) ||
      !isJSONInteger(field) ||
      compareJSONNumbers(field, 0) < 0 ||
      compareJSONNumbers(field, PORTABLE_LIMITS.maxSizeConstraint) > 0
    )
      throw new Error("plugin: schema size constraint is invalid");
    // Only the engine projection uses JS numbers. The published identity retains its lexeme.
    schema[key] = Number(jsonNumberLiteral(field));
  }
}

function admitChoiceConstraints(key: string, field: unknown): void {
  if (
    keywords[key]!.value === "required" &&
    (!Array.isArray(field) || field.some((name) => typeof name !== "string") || new Set(field).size !== field.length)
  )
    throw new Error("plugin: schema required members are invalid");
  if (keywords[key]!.value === "types") {
    const types = Array.isArray(field) ? field : [field];
    if (
      types.length === 0 ||
      types.some((type) => typeof type !== "string" || !profile.schema.types.includes(type)) ||
      new Set(types).size !== types.length
    )
      throw new Error("plugin: schema type is invalid");
  }
}

function admitAnnotations(key: string, field: unknown, patterns: Map<string, RegExp>): void {
  const shape = keywords[key]!.value;
  if (shape === "string" && typeof field !== "string") throw new Error("plugin: schema string constraint is invalid");
  if (shape === "boolean" && typeof field !== "boolean")
    throw new Error("plugin: schema boolean constraint is invalid");
  if (shape === "array" && !Array.isArray(field)) throw new Error("plugin: schema annotation must be an array");
  if (key === "$schema" && field !== profile.schema.dialect) throw new Error("plugin: unsupported schema dialect");
  if (key === "format") checkFormat(field);
  if (key === "pattern") {
    patterns.set(field as string, compilePattern(field as string));
  }
}

function admitSchemaKeywords(value: RecordValue, patterns: Map<string, RegExp>): void {
  for (const [key, field] of Object.entries(value)) {
    if (!Object.hasOwn(keywords, key)) throw new Error(`plugin: unsupported schema keyword ${key}`);
    // The graph already charged every original literal. Only the private
    // engine projection can collapse equal numbers and reordered objects.
    if (key === "enum") value.enum = new Set((field as unknown[]).map(jsonEqualityKey));
    if (key === "const") value.const = jsonEqualityKey(field);
    if (key === "patternProperties") {
      for (const name of Object.keys(field as RecordValue)) patterns.set(name, compilePattern(name));
    }
    admitNumericConstraints(value, key, field);
    admitChoiceConstraints(key, field);
    admitAnnotations(key, field, patterns);
  }
}

type SchemaValidator = Validator & { types: Record<string, (value: unknown) => boolean> };

function configureCollections(validator: SchemaValidator, graph: SchemaGraph): void {
  // The graph has already resolved every reference and charged the whole value.
  // Collection checks need one verdict, not a path and error list for each child.
  function predicate(schema: Schema | boolean, options: Options, ctx: SchemaContext) {
    if (typeof schema === "boolean") return () => schema;
    if (typeof schema.type === "string" && Object.keys(schema).length === 1) return validator.types[schema.type]!;
    return (child: unknown) => validator.validate(child, schema, options, ctx).valid;
  }

  validator.attributes.items = (value, schema, options, ctx) => {
    if (!Array.isArray(value)) return "";
    // The portable profile admits one item schema, never positional schemas.
    return value.every(predicate(schema.items as Schema, options, ctx)) ? "" : "items constraint failed";
  };
  validator.attributes.contains = (value, schema, options, ctx) => {
    if (!Array.isArray(value)) return "";
    return value.some(predicate(schema.contains!, options, ctx)) ? "" : "contains constraint failed";
  };
  validator.attributes.propertyNames = (value, schema, options, ctx) => {
    if (!isJSONObject(value)) return "";
    const accepts = predicate(schema.propertyNames!, options, ctx);
    for (const name in value) if (!accepts(name)) return "property name constraint failed";
    return "";
  };

  const fields: CustomProperty = (value, schema, options, ctx) => {
    if (!isJSONObject(value)) return "";
    const patterns = Object.entries(schema.patternProperties ?? {}).map(
      ([pattern, rule]) => [pattern, predicate(rule, options, ctx)] as const,
    );
    const additional =
      schema.additionalProperties === undefined ? undefined : predicate(schema.additionalProperties, options, ctx);
    for (const name in value) {
      let matched = schema.properties && Object.hasOwn(schema.properties, name);
      for (const [pattern, accepts] of patterns) {
        if (!graph.matches(pattern, name)) continue;
        if (!accepts(value[name])) return "pattern property constraint failed";
        matched = true;
      }
      if (!matched && additional && !additional(value[name])) return "additional property constraint failed";
    }
    return "";
  };
  validator.attributes.patternProperties = fields;
  validator.attributes.additionalProperties = (value, schema, options, ctx) =>
    schema.patternProperties ? "" : fields(value, schema, options, ctx);
}

/** Capture one bounded portable schema. The returned function admits and
 * copies each value under the same profile as a method input or result. */
export function compileSchema(source: unknown): (value: unknown) => JSONValue {
  const graph = new SchemaGraph(captureDescriptor(source));
  const validator = new Validator() as SchemaValidator;
  validator.types.number = numeric;
  validator.types.integer = isJSONInteger;
  validator.types.object = isJSONObject;
  configureCollections(validator, graph);
  // The engine's legacy not handler coerces subschemas to property keys.
  // Same-instance validation preserves prototype-free schemas and local refs.
  validator.attributes.not = ((value, schema, options, ctx) => {
    if (value === undefined) return "";
    return validator.validate(value, schema.not!, options, ctx).valid ? "not constraint failed" : "";
  }) as CustomProperty;
  validator.attributes.format = ((value: unknown, schema: Schema) =>
    validateFormat(schema.format!, value) ? "" : "format constraint failed") as CustomProperty;
  validator.attributes.pattern = ((value: unknown, schema: Schema) =>
    typeof value !== "string" || graph.matches(schema.pattern as string, value)
      ? ""
      : "pattern constraint failed") as CustomProperty;
  for (const [name, keyword] of Object.entries(keywords)) if (keyword.annotation) validator.attributes[name] = () => "";
  for (const [keyword, compare] of Object.entries({
    minimum: (left: JSONNumber, right: JSONNumber) => compareJSONNumbers(left, right) >= 0,
    maximum: (left: JSONNumber, right: JSONNumber) => compareJSONNumbers(left, right) <= 0,
    exclusiveMinimum: (left: JSONNumber, right: JSONNumber) => compareJSONNumbers(left, right) > 0,
    exclusiveMaximum: (left: JSONNumber, right: JSONNumber) => compareJSONNumbers(left, right) < 0,
    multipleOf,
  })) {
    validator.attributes[keyword] = ((value: unknown, schema: Schema) => {
      if (!numeric(value)) return "";
      const bound = (schema as RecordValue)[keyword];
      if (!numeric(bound)) throw new Error("plugin: invalid numeric schema constraint");
      return compare(value, bound) ? "" : "numeric constraint failed";
    }) as CustomProperty;
  }
  validator.attributes.enum = ((value: unknown, schema: Schema) => {
    const keys = (schema as RecordValue).enum as ReadonlySet<string | undefined>;
    return value === undefined || keys.has(jsonEqualityKey(value)) ? "" : "enum constraint failed";
  }) as CustomProperty;
  validator.attributes.const = ((value: unknown, schema: Schema) =>
    value === undefined || jsonEqualityKey(value) === schema.const ? "" : "const constraint failed") as CustomProperty;
  validator.attributes.uniqueItems = ((value: unknown, schema: Schema) => {
    if (!schema.uniqueItems || !Array.isArray(value)) return "";
    const seen = new Set<string | undefined>();
    for (const item of value) {
      const key = jsonEqualityKey(item);
      if (seen.has(key)) return "unique items constraint failed";
      seen.add(key);
    }
    return "";
  }) as CustomProperty;

  const schema = graph.schema;
  validator.addSchema(schema, schemaBase);
  const validate = (value: unknown) => {
    const captured = captureValue(value);
    graph.admitSize(captured.size);
    if (
      !validator.validate(captured.value, schema, { base: schemaBase, required: true, allowUnknownAttributes: false })
        .valid
    )
      throw new SchemaMismatch();
    return captured.value;
  };
  validator.validate(undefined, schema, { base: schemaBase, allowUnknownAttributes: false });
  return validate;
}

interface SchemaNode {
  schema: boolean | RecordValue;
  same: number[];
  descend: number[];
  local: number;
  unique: boolean;
  reference?: number;
}

const schemaBase = "https://frame.invalid/schema";

// The admitted graph owns each reference target. Engine pointers contain only
// generated indexes, so engine URI decoding cannot select a different schema
// or introduce a traversal edge absent from the profile's work budget.
class SchemaGraph {
  readonly schema: Schema;
  readonly #patterns = new Map<string, RegExp>();
  readonly #budget: ReturnType<typeof schemaWork>;

  constructor(document: unknown) {
    const nodes = schemaNodes(document);
    this.#budget = schemaWork(nodes);
    for (const node of nodes) {
      const schema = node.schema;
      if (typeof schema === "boolean") continue;
      admitSchemaKeywords(schema, this.#patterns);
      if (node.reference === undefined) continue;
      delete schema.$ref;
      schema.allOf = [...((schema.allOf as unknown[] | undefined) ?? []), this.#reference(node.reference)];
    }
    this.schema = Object.assign(Object.create(null), {
      $defs: Object.fromEntries(nodes.map((node, index) => [index, node.schema])),
      allOf: [this.#reference(0)],
    });
  }

  #reference(index: number): Schema {
    return Object.assign(Object.create(null), { $ref: schemaBase + "#/$defs/" + index });
  }

  matches(pattern: string, value: string): boolean {
    return this.#patterns.get(pattern)!.test(value);
  }

  admitSize(size: JSONSize): void {
    if (this.#budget.unique && size.equality > PORTABLE_LIMITS.maxEqualityWork)
      exceeded("schema equality work", PORTABLE_LIMITS.maxEqualityWork);
    if (this.#budget.work[size.depth]! > PORTABLE_LIMITS.maxValidationWork / (size.nodes + size.keys))
      exceeded("schema validation work", PORTABLE_LIMITS.maxValidationWork);
  }
}

function countEqualityWork(node: SchemaNode, key: string, field: unknown): void {
  if (key === "enum") {
    if (!Array.isArray(field) || !field.length) throw new Error("portable: enum requires a nonempty array");
    const weight = captureValue(field).size.weight - 1;
    if ((field.length - 1) * weight > PORTABLE_LIMITS.maxEqualityWork)
      exceeded("schema equality work", PORTABLE_LIMITS.maxEqualityWork);
    node.local += weight;
  } else if (key === "const") node.local += captureValue(field).size.weight;
  else if (key === "uniqueItems") node.unique = field === true;
}

function schemaNodes(document: unknown): SchemaNode[] {
  const nodes: SchemaNode[] = [];
  const paths = new Map<string, number>();
  const references: { source: number; path: string }[] = [];
  function visit(value: unknown, path: string): number {
    if (typeof value !== "boolean" && !isJSONObject(value))
      throw new Error("portable: schema must be an object or boolean");
    const index = nodes.length;
    const node: SchemaNode = { schema: value, same: [], descend: [], local: 1, unique: false };
    nodes.push(node);
    paths.set(path, index);
    if (typeof value === "boolean") return index;
    for (const [key, field] of Object.entries(value)) {
      if (key === "$ref") {
        references.push({ source: index, path: decodeURIComponent(localReference(field).slice(1)) });
        if (references.length > PORTABLE_LIMITS.maxReferences)
          exceeded("schema references", PORTABLE_LIMITS.maxReferences);
      }
      countEqualityWork(node, key, field);
      const childPath = path + "/" + pointerToken(key);
      for (const child of subschemas(key, field)) {
        const target = visit(child.value, childPath + child.suffix);
        if (child.edge) node[child.edge].push(target);
      }
    }
    return index;
  }
  visit(document, "");
  for (const ref of references) {
    const target = paths.get(ref.path);
    if (target === undefined) throw new Error("portable: unresolved schema reference");
    nodes[ref.source]!.same.push(target);
    nodes[ref.source]!.reference = target;
  }
  return nodes;
}

// This bound measures graph traversal without evaluating a predicate. The Go
// profile uses the same bound; engine projections cannot expand references.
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
