import type { Awaitable } from "../index.js";
import type { JSONNumber, JSONValue } from "../json.js";
import { createHash } from "node:crypto";
import { canonicalJSON, parseJSON } from "../json.js";
import { NAME_RULE, validName } from "../identity.js";
import { type compileSchema, MethodSchemas, runeCount, SchemaMismatch } from "./schema.js";
import {
  PROFILE,
  COMMAND_KIND,
  decodeMessage,
  type CapabilityDescriptor,
  type Invocation,
  type MethodDescriptor,
  type MethodKind,
} from "./profile.generated.js";
import { captureDescriptor, exceeded, PORTABLE_LIMITS } from "./limits.js";

export const PROTOCOL = PROFILE.protocol;
export const CONFLICT_CODE = PROFILE.conflictCode;
const MAX_UTF16_CODE_UNITS_PER_CODE_POINT = 2;
declare const authoringDescriptor: unique symbol;

export function validCommandID(value: unknown): value is string {
  return (
    typeof value === "string" &&
    value.length > 0 &&
    value.length <= MAX_UTF16_CODE_UNITS_PER_CODE_POINT * PORTABLE_LIMITS.maxCommandIDCharacters &&
    value.isWellFormed() &&
    runeCount(value) <= PORTABLE_LIMITS.maxCommandIDCharacters
  );
}

export function identifyJSON(value: unknown): Readonly<{ canonical: string; digest: string }> {
  const canonical = canonicalJSON(value);
  return Object.freeze({ canonical, digest: createHash("sha256").update(canonical).digest("hex") });
}

export function digestJSON(value: unknown): string {
  return identifyJSON(value).digest;
}

export function compareTokens(left: string, right: string): number {
  return Buffer.compare(Buffer.from(left), Buffer.from(right));
}

export function exactFields(
  value: unknown,
  required: readonly string[],
  optional: readonly string[] = [],
): asserts value is Record<string, unknown> {
  if (value === null || typeof value !== "object" || Array.isArray(value)) throw new TypeError("expected an object");
  const missing = required.find((key) => !Object.hasOwn(value, key));
  if (missing !== undefined) throw new TypeError(`the member ${missing} is missing`);
  const unknown = Object.keys(value).find((key) => !required.includes(key) && !optional.includes(key));
  if (unknown !== undefined) throw new TypeError(`the member ${unknown} is not known`);
}

export function messageOf(cause: unknown): string {
  return cause instanceof Error ? cause.message : String(cause);
}

export function describing<T>(subject: string, read: () => T): T {
  try {
    return read();
  } catch (cause) {
    const message = `${subject}: ${messageOf(cause)}`;
    throw cause instanceof SchemaMismatch ? new SchemaMismatch(message, { cause }) : new TypeError(message, { cause });
  }
}

export type { Method };

class Method {
  readonly descriptor: MethodDescriptor;
  readonly identityModel: MethodDescriptor;
  readonly identity: string;
  readonly admitInput: ReturnType<typeof compileSchema>;
  readonly admitOutput: ReturnType<typeof compileSchema>;
  readonly admitChunk?: ReturnType<typeof compileSchema>;

  constructor(descriptor: MethodDescriptor, schemas: MethodSchemas) {
    const { name } = descriptor;
    if (!validName(name)) throw new TypeError("the name of a method " + NAME_RULE);
    if (descriptor.target && !validName(descriptor.target)) {
      throw new TypeError(`the target of method ${name} ${NAME_RULE}`);
    }
    if (descriptor.target === "") {
      const { target: _, ...untargeted } = descriptor;
      this.descriptor = Object.freeze(untargeted);
    } else {
      this.descriptor = descriptor;
    }
    const input = describing(`input schema of method ${name}`, () => schemas.compile(descriptor.input));
    if (input.acceptsNull()) throw new TypeError(`the input schema of method ${name} must not allow null`);
    const output = describing(`output schema of method ${name}`, () => schemas.compile(descriptor.output));
    this.admitInput = (value) => describing(`input of method ${name}`, () => input.admit(value));
    this.admitOutput = (value) => describing(`result of method ${name}`, () => output.admit(value));
    if (Object.hasOwn(descriptor, "stream")) {
      const chunk = describing(`stream schema of method ${name}`, () => schemas.compile(descriptor.stream));
      this.admitChunk = (value) => describing(`chunk of method ${name}`, () => chunk.admit(value));
    }
    this.identityModel = Object.freeze({ ...this.descriptor, description: "" });
    this.identity = digestJSON(this.identityModel);
    Object.freeze(this);
  }

  admitInvocation(input: unknown, commandID: unknown): JSONValue {
    if (this.descriptor.kind === COMMAND_KIND) {
      if (!validCommandID(commandID)) {
        throw new TypeError(
          `command ${this.descriptor.name} needs a commandID of 1 to ${PORTABLE_LIMITS.maxCommandIDCharacters} characters`,
        );
      }
    } else if (commandID !== undefined) {
      throw new TypeError(`query ${this.descriptor.name} cannot have a commandID`);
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

function snapshot(value: unknown, subject: string): Record<string, unknown> {
  if (value === null || typeof value !== "object" || Array.isArray(value)) {
    throw new TypeError(`${subject} must be an object`);
  }
  return { ...value };
}

export function admitCallerInvocation(value: unknown): Invocation {
  const captured = snapshot(value, "an invocation");
  captured.target = snapshot(captured.target, "the target of an invocation");
  if (captured.parent === undefined) delete captured.parent;
  return freezeInvocation(decodeMessage("invocation", captured));
}

export function freezeInvocation(invocation: Invocation): Invocation {
  const { id, origin, parent, target } = invocation;
  if (!validName(id) || !validName(origin) || (parent && (!validName(parent) || parent === id))) {
    throw new TypeError("an invocation needs an ID and an origin without spaces, and its parent needs a different ID");
  }
  if (
    !validName(target.scope) ||
    !target.reference ||
    !target.reference.isWellFormed() ||
    /\p{Cc}/u.test(target.reference)
  ) {
    throw new TypeError("a target needs a scope without spaces, and a reference without control characters");
  }
  Object.freeze(target);
  if (parent === "") {
    const { parent: _, ...root } = invocation;
    return Object.freeze(root);
  }
  return Object.freeze(invocation);
}
export interface RequestOptions<C = unknown> {
  signal?: AbortSignal;
  onChunk?: (value: C) => Awaitable<void>;
  commandID?: string;
  /** Passes on the invocation that this call serves. */
  invocation?: Invocation;
}
export interface CallContext<C, K extends MethodKind = MethodKind> {
  readonly signal: AbortSignal;
  readonly commandID: K extends typeof COMMAND_KIND ? string : undefined;
  readonly invocation: Invocation | undefined;
  emit(value: C): Promise<void>;
}
type Chunk<M extends MethodDescriptor> = "stream" extends keyof M ? SchemaValue<M["stream"]> : never;
type MethodOptions<M extends MethodDescriptor> = Pick<RequestOptions, "signal" | "invocation"> &
  (M extends { stream: unknown } ? { onChunk: (value: Chunk<M>) => Awaitable<void> } : { onChunk?: never }) &
  (M["kind"] extends typeof COMMAND_KIND ? { commandID: string } : { commandID?: never });
type RequestArguments<M extends MethodDescriptor> = MethodDescriptor extends M
  ? [options?: RequestOptions<Chunk<M>>]
  : M extends { kind: typeof COMMAND_KIND } | { stream: unknown }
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
    if (typeof source === "string" && Buffer.byteLength(source) > PORTABLE_LIMITS.maxDescriptorBytes) {
      exceeded("the bytes of a descriptor", PORTABLE_LIMITS.maxDescriptorBytes);
    }
    const descriptor = decodeMessage(
      "capability",
      captureDescriptor(typeof source === "string" ? parseJSON(source) : source),
    );
    const { reference, protocol } = descriptor;
    if (!validName(reference)) throw new TypeError("the reference of a capability " + NAME_RULE);
    if (protocol !== PROTOCOL) {
      throw new TypeError(`capability ${reference} has the protocol ${protocol}, not ${PROTOCOL}`);
    }
    if (descriptor.methods.length === 0) throw new TypeError(`capability ${reference} has no methods`);
    if (descriptor.methods.length > PORTABLE_LIMITS.maxMethods) {
      exceeded("the number of methods", PORTABLE_LIMITS.maxMethods);
    }
    const schemas = new MethodSchemas();
    const methods = descriptor.methods
      .map((value) => new Method(value, schemas))
      .sort((a, b) => compareTokens(a.descriptor.name, b.descriptor.name));
    this.#methods = new Map(methods.map((method) => [method.descriptor.name, method]));
    if (this.#methods.size !== methods.length) {
      throw new TypeError(`capability ${reference} has two methods with the same name`);
    }
    this.descriptor = Object.freeze({
      ...descriptor,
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
    const captured = { ...handlers };
    describing(`the handlers of capability ${this.descriptor.reference}`, () => {
      exactFields(
        captured,
        this.descriptor.methods.map((method) => method.name),
      );
      for (const [name, handler] of Object.entries(captured)) {
        if (typeof handler !== "function") throw new TypeError(`the member ${name} is not a function`);
      }
    });
    Object.freeze(captured);
    return captured;
  }

  method(name: string): Method {
    const method = this.#methods.get(name);
    if (!method) throw new TypeError(`capability ${this.descriptor.reference} has no method ${name}`);
    return method;
  }
}
