import type { Awaitable } from "../index.js";
import type { JSONNumber, JSONValue } from "../json.js";
import { createHash } from "node:crypto";
import { canonicalJSON, parseJSON } from "../json.js";
import { validName } from "../identity.js";
import { type compileSchema, MethodSchemas } from "./schema.js";
import profile from "./profile.generated.json" with { type: "json" };
import wireProfile from "./wire-profile.generated.json" with { type: "json" };
import { captureDescriptor, exceeded, PORTABLE_LIMITS } from "./limits.js";

export const PROTOCOL = profile.protocol;
export const CONFLICT_CODE = profile.conflictCode;
const maximumUTF16CodeUnitsPerCodePoint = 2;
declare const authoringDescriptor: unique symbol;

export function validCommandID(value: unknown): value is string {
  return (
    typeof value === "string" &&
    value.length > 0 &&
    value.length <= maximumUTF16CodeUnitsPerCodePoint * PORTABLE_LIMITS.maxCommandIDCharacters &&
    value.isWellFormed() &&
    [...value].length <= PORTABLE_LIMITS.maxCommandIDCharacters
  );
}

export interface MethodDescriptor {
  readonly name: string;
  readonly kind: "query" | "command";
  readonly target?: string;
  readonly description: string;
  readonly input: unknown;
  readonly output: unknown;
  readonly stream?: unknown;
}
export interface CapabilityDescriptor {
  readonly protocol: string;
  readonly reference: string;
  readonly methods: readonly MethodDescriptor[];
}

/** Capture the canonical text and the digest of those exact UTF-8 bytes together. */
export function identifyJSON(value: unknown): Readonly<{ canonical: string; digest: string }> {
  const canonical = canonicalJSON(value);
  return Object.freeze({ canonical, digest: createHash("sha256").update(canonical).digest("hex") });
}

export function digestJSON(value: unknown): string {
  return identifyJSON(value).digest;
}

export function compareTokens(left: string, right: string): number {
  // Go orders protocol tokens by UTF-8 bytes, independently of JSON key order.
  return Buffer.compare(Buffer.from(left), Buffer.from(right));
}
/** The member set of a Go-owned wire type, projected by its owner. */
export interface Shape {
  readonly required: readonly string[];
  readonly optional: readonly string[];
}

export function admitShape(value: unknown, shape: Shape): asserts value is Record<string, unknown> {
  exactFields(value, shape.required, shape.optional);
}

export function exactFields(
  value: unknown,
  required: readonly string[],
  optional: readonly string[] = [],
): asserts value is Record<string, unknown> {
  if (
    value === null ||
    typeof value !== "object" ||
    Array.isArray(value) ||
    required.some((key) => !Object.hasOwn(value, key)) ||
    Object.keys(value).some((key) => !required.includes(key) && !optional.includes(key))
  )
    throw new Error("plugin: invalid protocol members");
}

function admitMethodDescriptor(value: unknown): asserts value is MethodDescriptor {
  admitShape(value, profile.descriptors.method);
  if (
    !validName(value.name) ||
    (value.target !== undefined && value.target !== "" && !validName(value.target)) ||
    typeof value.kind !== "string" ||
    !profile.descriptors.methodKinds.includes(value.kind) ||
    typeof value.description !== "string"
  )
    throw new Error("plugin: invalid method contract");
}

export type { Method };

class Method {
  readonly descriptor: MethodDescriptor;
  readonly identityModel: MethodDescriptor;
  readonly identity: string;
  readonly admitInput: ReturnType<typeof compileSchema>;
  readonly admitOutput: ReturnType<typeof compileSchema>;
  readonly admitChunk?: ReturnType<typeof compileSchema>;

  // Capability owns the bounded, frozen descriptor shared with this member.
  constructor(descriptor: unknown, schemas: MethodSchemas) {
    admitMethodDescriptor(descriptor);
    // Go omits the zero target from both the descriptor and callable identity.
    if (descriptor.target === "") {
      const { target: _, ...untargeted } = descriptor;
      this.descriptor = Object.freeze(untargeted);
    } else this.descriptor = descriptor;
    const input = schemas.compile(descriptor.input);
    if (input.acceptsNull()) throw new Error("plugin: method input must exclude null");
    this.admitInput = input.admit;
    this.admitOutput = schemas.compile(descriptor.output).admit;
    if (Object.hasOwn(descriptor, "stream")) this.admitChunk = schemas.compile(descriptor.stream).admit;
    // Presentation prose does not change callable identity. Exact schemas do.
    this.identityModel = Object.freeze({ ...this.descriptor, description: "" });
    this.identity = digestJSON(this.identityModel);
    Object.freeze(this);
  }

  admitInvocation(input: unknown, commandID: unknown): JSONValue {
    if (this.descriptor.kind === "command") {
      if (!validCommandID(commandID)) throw new TypeError("plugin: bounded command identity required");
    } else if (commandID !== undefined) {
      throw new TypeError("plugin: query must not carry a command identity");
    }
    return this.admitInput(input);
  }
}

type RequiredKeys<S> = S extends { required: readonly (infer K extends string)[] } ? K : never;

type LiteralValue<T> = T extends JSONNumber
  ? JSONNumber
  : T extends object
    ? keyof T extends never
      ? Record<string, never>
      : { -readonly [K in keyof T]: LiteralValue<T[K]> }
    : T;

type SchemaProperties<S> = S extends { properties: infer P } ? P : Record<never, never>;
type AdditionalValue<S> = S extends { patternProperties: unknown }
  ? unknown
  : S extends { additionalProperties: infer A }
    ? SchemaValue<A>
    : unknown;
type PropertyValue<S, K extends PropertyKey> = K extends keyof SchemaProperties<S>
  ? SchemaValue<SchemaProperties<S>[K]>
  : AdditionalValue<S>;
type ObjectMembers<S> = { [K in RequiredKeys<S>]: PropertyValue<S, K> } & {
  [K in Exclude<keyof SchemaProperties<S>, RequiredKeys<S>>]?: PropertyValue<S, K>;
};
type ObjectValue<S> = ObjectMembers<S> &
  (S extends { patternProperties: unknown }
    ? Record<string, unknown>
    : S extends { additionalProperties: false }
      ? [keyof SchemaProperties<S> | RequiredKeys<S>] extends [never]
        ? Record<string, never>
        : unknown
      : Record<string, AdditionalValue<S> | PropertyValue<S, keyof SchemaProperties<S>>>);
type SchemaKindValue<S, K> = K extends "string"
  ? string
  : K extends "boolean"
    ? boolean
    : K extends "integer" | "number"
      ? JSONNumber
      : K extends "null"
        ? null
        : K extends "array"
          ? S extends { items: infer T }
            ? SchemaValue<T>[]
            : unknown[]
          : K extends "object"
            ? ObjectValue<S>
            : unknown;
type DeclaredTypeValue<S> = S extends { type: infer K }
  ? SchemaKindValue<S, K extends readonly unknown[] ? K[number] : K>
  : unknown;
type SchemaValue<S> = S extends false
  ? never
  : DeclaredTypeValue<S> &
      (S extends { const: infer T } ? LiteralValue<T> : unknown) &
      (S extends { enum: readonly (infer T)[] } ? LiteralValue<T> : unknown);
export interface ServiceContract {
  readonly descriptor: CapabilityDescriptor;
  readonly identity: string;
  method(name: string): Method;
  implement(handlers: unknown): Readonly<Record<string, unknown>>;
}
type Described<C extends ServiceContract> =
  C extends Capability<infer D> ? D["methods"][number] : C["descriptor"]["methods"][number];
/** Calling-owner evidence. It grants no authority; the receiving business owner decides what it permits. */
export interface Invocation {
  readonly id: string;
  readonly origin: string;
  readonly parent?: string;
  readonly target: { readonly scope: string; readonly reference: string };
}

// A getter can remove a later field after the initial shape check.
function ownField(record: Record<string, unknown>, key: string): unknown {
  return Object.hasOwn(record, key) ? record[key] : undefined;
}

export function admitCallerInvocation(value: unknown): Invocation {
  admitShape(value, wireProfile.shapes.invocation);
  const id = ownField(value, "id");
  const origin = ownField(value, "origin");
  const target = ownField(value, "target");
  const parent = ownField(value, "parent");
  admitShape(target, wireProfile.shapes.target);
  const scope = ownField(target, "scope");
  const reference = ownField(target, "reference");
  if (
    !validName(id) ||
    !validName(origin) ||
    (parent !== undefined && (!validName(parent) || parent === id)) ||
    !validName(scope) ||
    typeof reference !== "string" ||
    reference.length === 0 ||
    !reference.isWellFormed() ||
    /\p{Cc}/u.test(reference)
  )
    throw new TypeError("invalid calling-owner evidence");
  return Object.freeze({
    id,
    origin,
    ...(parent === undefined ? {} : { parent }),
    target: Object.freeze({ scope, reference }),
  });
}
export interface RequestOptions<C = unknown> {
  signal?: AbortSignal;
  onChunk?: (value: C) => Awaitable<void>;
  commandID?: string;
  /** Relays the evidence of the call this request serves. */
  invocation?: Invocation;
}
export interface CallContext<C, K extends MethodDescriptor["kind"] = MethodDescriptor["kind"]> {
  readonly signal: AbortSignal;
  readonly commandID: K extends "command" ? string : undefined;
  /** The caller's evidence, when it sent any. */
  readonly invocation: Invocation | undefined;
  emit(value: C): Promise<void>;
}
type Chunk<M extends MethodDescriptor> = "stream" extends keyof M ? SchemaValue<M["stream"]> : never;
type MethodOptions<M extends MethodDescriptor> = Pick<RequestOptions, "signal" | "invocation"> &
  (M extends { stream: unknown } ? { onChunk: (value: Chunk<M>) => Awaitable<void> } : { onChunk?: never }) &
  (M["kind"] extends "command" ? { commandID: string } : { commandID?: never });
type RequestArguments<M extends MethodDescriptor> = MethodDescriptor extends M
  ? [options?: RequestOptions<Chunk<M>>]
  : M extends { kind: "command" } | { stream: unknown }
    ? [options: MethodOptions<M>]
    : [options?: MethodOptions<M>];
export type Client<C extends ServiceContract> = {
  readonly [M in Described<C> as M["name"]]: (
    input: SchemaValue<M["input"]>,
    ...request: RequestArguments<M>
  ) => Promise<SchemaValue<M["output"]>>;
};
type MethodHandlers<Methods extends MethodDescriptor> = {
  [M in Methods as M["name"]]: (
    input: SchemaValue<M["input"]>,
    context: CallContext<Chunk<M>, M["kind"]>,
  ) => Awaitable<SchemaValue<M["output"]>>;
};
export type Handlers<C extends ServiceContract> = MethodHandlers<Described<C>>;

export class Capability<const D extends CapabilityDescriptor = CapabilityDescriptor> {
  declare private readonly [authoringDescriptor]: D;
  readonly descriptor: CapabilityDescriptor;
  readonly identityModel: CapabilityDescriptor;
  readonly identity: string;
  readonly #methods: ReadonlyMap<string, Method>;

  constructor(source: D);
  constructor(source: CapabilityDescriptor extends D ? unknown : never);
  constructor(source: unknown) {
    if (typeof source === "string" && Buffer.byteLength(source) > PORTABLE_LIMITS.maxDescriptorBytes)
      exceeded("descriptor bytes", PORTABLE_LIMITS.maxDescriptorBytes);
    const descriptor: unknown = captureDescriptor(typeof source === "string" ? parseJSON(source) : source);
    admitShape(descriptor, profile.descriptors.capability);
    if (
      descriptor.protocol !== PROTOCOL ||
      !validName(descriptor.reference) ||
      !Array.isArray(descriptor.methods) ||
      descriptor.methods.length === 0
    )
      throw new Error("plugin: invalid capability contract");
    if (descriptor.methods.length > PORTABLE_LIMITS.maxMethods)
      exceeded("capability methods", PORTABLE_LIMITS.maxMethods);
    const schemas = new MethodSchemas();
    const methods = descriptor.methods
      .map((value) => new Method(value, schemas))
      .sort((a, b) => compareTokens(a.descriptor.name, b.descriptor.name));
    this.#methods = new Map(methods.map((method) => [method.descriptor.name, method]));
    if (this.#methods.size !== methods.length) throw new Error("plugin: duplicate capability method");
    this.descriptor = Object.freeze({
      protocol: descriptor.protocol,
      reference: descriptor.reference,
      methods: Object.freeze(methods.map((method) => method.descriptor)),
    });
    this.identityModel = Object.freeze({
      ...this.descriptor,
      methods: Object.freeze(methods.map((method) => method.identityModel)),
    });
    this.identity = digestJSON(this.identityModel);
    Object.freeze(this);
  }
  implement(handlers: MethodHandlers<D["methods"][number]>): MethodHandlers<D["methods"][number]> {
    if (handlers === null || typeof handlers !== "object" || Array.isArray(handlers))
      throw new TypeError("plugin: method implementation must be an object");
    const captured = { ...handlers };
    exactFields(
      captured,
      this.descriptor.methods.map((method) => method.name),
    );
    if (Object.values(captured).some((handler) => typeof handler !== "function"))
      throw new TypeError("required member is not callable");
    Object.freeze(captured);
    return captured;
  }

  method(name: string): Method {
    const method = this.#methods.get(name);
    if (!method) throw new Error("plugin: capability method is not published");
    return method;
  }
}
