// Code generated from frame/sdk/go and frame/internal/duplex. DO NOT EDIT.

export const profile = {
  "conflictCode": "command_conflict",
  "protocol": "io.github.tangerg.frame/portable/1",
  "limits": {
    "maxDescriptorBytes": 1048576,
    "maxJSONDepth": 64,
    "maxDescriptorNodes": 16384,
    "maxValueNodes": 33554432,
    "maxReferences": 1024,
    "maxReferenceDepth": 64,
    "maxReferenceWork": 16384,
    "maxValidationWork": 268435456,
    "maxEqualityWork": 1048576,
    "maxNumberBytes": 1024,
    "maxAbsExponent": 4096,
    "maxPatternBytes": 512,
    "maxPatternRepeat": 256,
    "maxSizeConstraint": 9007199254740991,
    "maxMethods": 256,
    "maxCommandIDCharacters": 256
  },
  "pattern": {
    "literalEscapes": "\\^$.*+?()[]{}|/",
    "hexWidth": 2,
    "escapes": [
      {
        "name": "d",
        "expression": "[\\u{30}-\\u{39}]",
        "atom": "set"
      },
      {
        "name": "D",
        "expression": "[\\u{0}-\\u{2f}\\u{3a}-\\u{10ffff}]",
        "atom": "set"
      },
      {
        "name": "s",
        "expression": "[\\u{9}-\\u{a}\\u{c}-\\u{d}\\u{20}]",
        "atom": "set"
      },
      {
        "name": "S",
        "expression": "[\\u{0}-\\u{8}\\u{b}\\u{e}-\\u{1f}\\u{21}-\\u{10ffff}]",
        "atom": "set"
      },
      {
        "name": "w",
        "expression": "[\\u{30}-\\u{39}\\u{41}-\\u{5a}\\u{5f}\\u{61}-\\u{7a}]",
        "atom": "set"
      },
      {
        "name": "W",
        "expression": "[\\u{0}-\\u{2f}\\u{3a}-\\u{40}\\u{5b}-\\u{5e}\\u{60}\\u{7b}-\\u{10ffff}]",
        "atom": "set"
      },
      {
        "name": "b",
        "expression": "\\b",
        "atom": "assertion"
      },
      {
        "name": "B",
        "expression": "\\B(?=[\\s\\S]|$)",
        "atom": "assertion"
      },
      {
        "name": "f",
        "expression": "[\\u{c}]",
        "atom": "rune"
      },
      {
        "name": "n",
        "expression": "[\\u{a}]",
        "atom": "rune"
      },
      {
        "name": "r",
        "expression": "[\\u{d}]",
        "atom": "rune"
      },
      {
        "name": "t",
        "expression": "[\\u{9}]",
        "atom": "rune"
      },
      {
        "name": "v",
        "expression": "[\\u{b}]",
        "atom": "rune"
      }
    ],
    "variableWidth": "*+?|()}",
    "dot": "[^\\n]"
  },
  "resourceUriPattern": "^(?<scheme>[a-zA-Z][a-zA-Z0-9+.-]*):(?://(?<user>(?:(?:(?:[a-zA-Z0-9._~!$&'()*+,;=-]|[^\u0000-   - \u2028\u2029  　])|%[a-fA-F0-9]{2})|:)*@)?(?<host>(?:[a-zA-Z0-9._~!$&'()*+,;=-]|[^\u0000-   - \u2028\u2029  　])+|\\[(?<ip>[a-fA-F0-9:.]+)\\])(?::(?<port>[0-9]+))?(?:/(?:(?:(?:(?:[a-zA-Z0-9._~!$&'()*+,;=-]|[^\u0000-   - \u2028\u2029  　])|%[a-fA-F0-9]{2})|[:@])|/)*)?|///(?:(?:(?:(?:[a-zA-Z0-9._~!$&'()*+,;=-]|[^\u0000-   - \u2028\u2029  　])|%[a-fA-F0-9]{2})|[:@])|/)*|/|/?(?:(?:(?:[a-zA-Z0-9._~!$&'()*+,;=-]|[^\u0000-   - \u2028\u2029  　])|%[a-fA-F0-9]{2})|[:@])(?:(?:(?:(?:[a-zA-Z0-9._~!$&'()*+,;=-]|[^\u0000-   - \u2028\u2029  　])|%[a-fA-F0-9]{2})|[:@])|/)*)(?:\\?(?:(?:(?:(?:[a-zA-Z0-9._~!$&'()*+,;=-]|[^\u0000-   - \u2028\u2029  　])|%[a-fA-F0-9]{2})|[:@])|[/?])*)?(?:#(?:(?:(?:(?:[a-zA-Z0-9._~!$&'()*+,;=-]|[^\u0000-   - \u2028\u2029  　])|%[a-fA-F0-9]{2})|[:@])|[/?])*)?$",
  "formats": {
    "base64": "base64",
    "mediaType": "media-type",
    "resourceUri": "resource-uri",
    "date": "date",
    "time": "time",
    "dateTime": "date-time",
    "uuid": "uuid",
    "jsonPointer": "json-pointer",
    "relativeJSONPointer": "relative-json-pointer"
  },
  "schema": {
    "dialect": "https://json-schema.org/draft/2020-12/schema",
    "types": [
      "null",
      "boolean",
      "object",
      "array",
      "number",
      "integer",
      "string"
    ],
    "keywords": [
      [
        "$comment",
        {
          "value": "string",
          "annotation": true
        }
      ],
      [
        "$defs",
        {
          "children": "map",
          "annotation": true
        }
      ],
      [
        "$ref",
        {
          "value": "string"
        }
      ],
      [
        "$schema",
        {
          "value": "string",
          "annotation": true
        }
      ],
      [
        "additionalProperties",
        {
          "children": "schema",
          "edge": "descend"
        }
      ],
      [
        "allOf",
        {
          "children": "array",
          "edge": "same"
        }
      ],
      [
        "anyOf",
        {
          "children": "array",
          "edge": "same"
        }
      ],
      [
        "const",
        {}
      ],
      [
        "contains",
        {
          "children": "schema",
          "edge": "descend"
        }
      ],
      [
        "contentEncoding",
        {
          "value": "string",
          "annotation": true
        }
      ],
      [
        "contentMediaType",
        {
          "value": "string",
          "annotation": true
        }
      ],
      [
        "default",
        {
          "annotation": true
        }
      ],
      [
        "definitions",
        {
          "children": "map",
          "annotation": true
        }
      ],
      [
        "deprecated",
        {
          "value": "boolean",
          "annotation": true
        }
      ],
      [
        "description",
        {
          "value": "string",
          "annotation": true
        }
      ],
      [
        "else",
        {
          "children": "schema",
          "edge": "same"
        }
      ],
      [
        "enum",
        {
          "value": "enum"
        }
      ],
      [
        "examples",
        {
          "value": "array",
          "annotation": true
        }
      ],
      [
        "exclusiveMaximum",
        {
          "value": "number"
        }
      ],
      [
        "exclusiveMinimum",
        {
          "value": "number"
        }
      ],
      [
        "format",
        {
          "value": "string"
        }
      ],
      [
        "if",
        {
          "children": "schema",
          "edge": "same"
        }
      ],
      [
        "items",
        {
          "children": "schema",
          "edge": "descend"
        }
      ],
      [
        "maxItems",
        {
          "value": "size"
        }
      ],
      [
        "maxLength",
        {
          "value": "size"
        }
      ],
      [
        "maxProperties",
        {
          "value": "size"
        }
      ],
      [
        "maximum",
        {
          "value": "number"
        }
      ],
      [
        "minItems",
        {
          "value": "size"
        }
      ],
      [
        "minLength",
        {
          "value": "size"
        }
      ],
      [
        "minProperties",
        {
          "value": "size"
        }
      ],
      [
        "minimum",
        {
          "value": "number"
        }
      ],
      [
        "multipleOf",
        {
          "value": "positive-number"
        }
      ],
      [
        "not",
        {
          "children": "schema",
          "edge": "same"
        }
      ],
      [
        "oneOf",
        {
          "children": "array",
          "edge": "same"
        }
      ],
      [
        "pattern",
        {
          "value": "string"
        }
      ],
      [
        "patternProperties",
        {
          "children": "map",
          "edge": "descend"
        }
      ],
      [
        "properties",
        {
          "children": "map",
          "edge": "descend"
        }
      ],
      [
        "propertyNames",
        {
          "children": "schema",
          "edge": "descend"
        }
      ],
      [
        "readOnly",
        {
          "value": "boolean",
          "annotation": true
        }
      ],
      [
        "required",
        {
          "value": "required"
        }
      ],
      [
        "then",
        {
          "children": "schema",
          "edge": "same"
        }
      ],
      [
        "title",
        {
          "value": "string",
          "annotation": true
        }
      ],
      [
        "type",
        {
          "value": "types"
        }
      ],
      [
        "uniqueItems",
        {
          "value": "boolean"
        }
      ],
      [
        "writeOnly",
        {
          "value": "boolean",
          "annotation": true
        }
      ]
    ]
  }
} as const;

export const wire = {
  "maxFrameBytes": 67108864,
  "maxInFlight": 128,
  "methods": {
    "hello": "hello",
    "prepare": "prepare",
    "activate": "activate",
    "call": "call",
    "chunk": "chunk",
    "cancel": "cancel",
    "close": "close"
  },
  "errors": {
    "invalid": "invalid_request",
    "capacity": "capacity",
    "contract": "contract_mismatch",
    "unknown": "outcome_unknown",
    "closed": "closed",
    "cancelled": "cancelled"
  }
} as const;

export const startup = {
  "initial": 0,
  "prepare": {
    "before": 1,
    "running": 2,
    "complete": 3
  },
  "activate": {
    "before": 3,
    "running": 4,
    "complete": 5
  }
} as const;

export const COMMAND_KIND = "command" satisfies MethodKind;
export const PROCESS_PROTOCOL = "85d62b9b733f0f4c7f3e5770cad44c082567d03055e9b26b47a25a080f6b3c20";
export const FRAME_DELIMITER = "\n";
export const MAX_REQUEST_SEQUENCE = 18446744073709551615n;
export const WRITE_CAPACITY = 256;
export const ACKNOWLEDGED = true;

import { ContractKindValues, ContractModeValues, validDigest } from "../index.js";

import { isJSONNumber, isJSONInteger, compareJSONNumbers } from "../json.js";

function wireInteger(value: unknown, minimum: bigint, maximum: bigint): boolean {
  return isJSONNumber(value) && isJSONInteger(value) &&
    compareJSONNumbers(value, minimum) >= 0 && compareJSONNumbers(value, maximum) <= 0;
}

function wireObject<T>(fields: readonly [name: string, matches: (member: unknown) => boolean, optional?: "optional"][]): (value: unknown) => value is T {
  const names = new Set(fields.map(([name]) => name));
  return (value: unknown): value is T => {
    if (value === null || typeof value !== "object" || Array.isArray(value)) return false;
    if (!Object.keys(value).every((name) => names.has(name))) return false;
    const record = value as Record<string, unknown>;
    return fields.every(([name, matches, optional]) =>
      Object.hasOwn(record, name) ? matches(record[name]) : optional === "optional");
  };
}

function wireArray(value: unknown, matches: (item: unknown) => boolean): value is readonly unknown[] {
  if (!Array.isArray(value)) return false;
  for (let index = 0; index < value.length; index++) {
    if (!Object.hasOwn(value, index) || !matches(value[index])) return false;
  }
  return true;
}

import { isJSONObject } from "../json.js";

function wireMap(value: unknown, matches: (item: unknown) => boolean): boolean {
  if (!isJSONObject(value)) return false;
  for (const key of Object.keys(value)) {
    if (!matches(value[key])) return false;
  }
  return true;
}

const matchesWireCapabilityDescriptor: (value: unknown) => value is CapabilityDescriptor = wireObject([
  ["protocol", (member) => typeof member === "string"],
  ["reference", (member) => typeof member === "string"],
  ["methods", (member) => wireArray(member, (item: unknown) => matchesWireMethodDescriptor(item))],
]);

function matchesWireContractKind(value: unknown): value is import("../index.js").ContractKind {
  return typeof value === "string" && ContractKindValues.includes(value as import("../index.js").ContractKind);
}

function matchesWireContractMode(value: unknown): value is import("../index.js").ContractMode {
  return typeof value === "string" && ContractModeValues.includes(value as import("../index.js").ContractMode);
}

const matchesWireContractRef: (value: unknown) => value is import("../index.js").ContractRef = wireObject([
  ["name", (member) => typeof member === "string"],
  ["version", (member) => typeof member === "string"],
  ["digest", (member) => matchesWireDigest(member)],
  ["kind", (member) => matchesWireContractKind(member)],
  ["mode", (member) => matchesWireContractMode(member)],
]);

function matchesWireDigest(value: unknown): value is import("../index.js").Digest {
  return value === "" || validDigest(value);
}

const matchesWireExportRef: (value: unknown) => value is ExportRef = wireObject([
  ["installationId", (member) => matchesWireInstallationID(member)],
  ["release", (member) => matchesWireDigest(member)],
  ["unitId", (member) => matchesWireUnitID(member)],
  ["export", (member) => typeof member === "string"],
  ["contract", (member) => matchesWireContractRef(member)],
]);

function matchesWireInstallationID(value: unknown): value is InstallationID {
  return typeof value === "string";
}

const matchesWireInvocation: (value: unknown) => value is Invocation = wireObject([
  ["id", (member) => typeof member === "string"],
  ["origin", (member) => matchesWireOrigin(member)],
  ["parent", (member) => typeof member === "string", "optional"],
  ["target", (member) => matchesWireTarget(member)],
]);

function matchesWireJSON(value: unknown): value is JSON {
  return value !== undefined;
}

const matchesWireMethodDescriptor: (value: unknown) => value is MethodDescriptor = wireObject([
  ["name", (member) => typeof member === "string"],
  ["kind", (member) => matchesWireMethodKind(member)],
  ["target", (member) => typeof member === "string", "optional"],
  ["description", (member) => typeof member === "string"],
  ["input", (member) => matchesWireValue(member)],
  ["output", (member) => matchesWireValue(member)],
  ["stream", (member) => matchesWireValue(member), "optional"],
]);

function matchesWireMethodKind(value: unknown): value is MethodKind {
  return typeof value === "string" && MethodKindValues.includes(value as MethodKind);
}

function matchesWireOrigin(value: unknown): value is Origin {
  return typeof value === "string";
}

const matchesWireProblem: (value: unknown) => value is Problem = wireObject([
  ["code", (member) => typeof member === "string"],
  ["message", (member) => typeof member === "string"],
]);

const matchesWireRefusal: (value: unknown) => value is Refusal = wireObject([
  ["code", (member) => typeof member === "string"],
  ["message", (member) => typeof member === "string"],
]);

const matchesWireTarget: (value: unknown) => value is Target = wireObject([
  ["scope", (member) => typeof member === "string"],
  ["reference", (member) => typeof member === "string"],
]);

function matchesWireUnitID(value: unknown): value is UnitID {
  return typeof value === "string";
}

function matchesWireValue(value: unknown): value is Value {
  return value !== undefined;
}

const matchesWirecallParams: (value: unknown) => value is callParams = wireObject([
  ["handle", (member) => typeof member === "string"],
  ["member", (member) => typeof member === "string"],
  ["input", (member) => matchesWireJSON(member)],
  ["commandID", (member) => typeof member === "string", "optional"],
  ["stream", (member) => typeof member === "string", "optional"],
  ["invocation", (member) => matchesWireInvocation(member), "optional"],
]);

const matchesWirecancelMessage: (value: unknown) => value is cancelMessage = wireObject([
  ["method", (member) => typeof member === "string"],
  ["params", (member) => matchesWirecancelParams(member)],
]);

const matchesWirecancelParams: (value: unknown) => value is cancelParams = wireObject([
  ["id", (member) => typeof member === "string"],
]);

const matchesWirechunkParams: (value: unknown) => value is chunkParams = wireObject([
  ["stream", (member) => typeof member === "string"],
  ["value", (member) => matchesWireJSON(member)],
]);

const matchesWiredescription: (value: unknown) => value is description = wireObject([
  ["protocol", (member) => matchesWireDigest(member)],
  ["maxFrameBytes", (member) => wireInteger(member, -9223372036854775808n, 9223372036854775807n)],
  ["unit", (member) => typeof member === "string"],
  ["exports", (member) => wireMap(member, (item: unknown) => typeof item === "string")],
  ["imports", (member) => wireMap(member, (item: unknown) => typeof item === "string")],
]);

const matchesWirefailureMessage: (value: unknown) => value is failureMessage = wireObject([
  ["id", (member) => typeof member === "string"],
  ["error", (member) => matchesWireProblem(member)],
]);

const matchesWirehello: (value: unknown) => value is hello = wireObject([
  ["protocol", (member) => matchesWireDigest(member)],
  ["maxFrameBytes", (member) => wireInteger(member, -9223372036854775808n, 9223372036854775807n)],
]);

const matchesWireoffered: (value: unknown) => value is offered = wireObject([
  ["handle", (member) => typeof member === "string"],
  ["source", (member) => matchesWireExportRef(member)],
  ["valueContract", (member) => matchesWireContractRef(member), "optional"],
]);

const matchesWirepreparation: (value: unknown) => value is preparation = wireObject([
  ["imports", (member) => wireMap(member, (item: unknown) => wireArray(item, (item: unknown) => matchesWireoffered(item)))],
]);

const matchesWirerefusalMessage: (value: unknown) => value is refusalMessage = wireObject([
  ["id", (member) => typeof member === "string"],
  ["refusal", (member) => matchesWireRefusal(member)],
]);

const matchesWirerequestMessage: (value: unknown) => value is requestMessage = wireObject([
  ["id", (member) => typeof member === "string"],
  ["method", (member) => typeof member === "string"],
  ["params", (member) => matchesWireValue(member)],
]);

const matchesWireresultMessage: (value: unknown) => value is resultMessage = wireObject([
  ["id", (member) => typeof member === "string"],
  ["result", (member) => matchesWireValue(member)],
]);

const wireValues = {
  ["call"]: matchesWirecallParams,
  ["cancel"]: matchesWirecancelMessage,
  ["cancelled"]: matchesWirecancelParams,
  ["capability"]: matchesWireCapabilityDescriptor,
  ["chunk"]: matchesWirechunkParams,
  ["contract"]: matchesWireContractRef,
  ["description"]: matchesWiredescription,
  ["failure"]: matchesWirefailureMessage,
  ["grant"]: matchesWireoffered,
  ["hello"]: matchesWirehello,
  ["invocation"]: matchesWireInvocation,
  ["preparation"]: matchesWirepreparation,
  ["problem"]: matchesWireProblem,
  ["refusal"]: matchesWireRefusal,
  ["refused"]: matchesWirerefusalMessage,
  ["request"]: matchesWirerequestMessage,
  ["result"]: matchesWireresultMessage,
  ["source"]: matchesWireExportRef,
  ["target"]: matchesWireTarget,
} as const;

export type Messages = {
  [K in keyof typeof wireValues]: (typeof wireValues)[K] extends (value: unknown) => value is infer T ? T : never;
};

export function decodeMessage<K extends keyof Messages>(name: K, value: unknown): Messages[K] {
  if (!Object.hasOwn(wireValues, name) || !wireValues[name](value))
    throw new TypeError("invalid process message");
  return value as Messages[K];
}

export interface CapabilityDescriptor {
  readonly protocol: string;
  readonly reference: string;
  readonly methods: readonly MethodDescriptor[];
}

export interface ExportRef {
  readonly installationId: InstallationID;
  readonly release: import("../index.js").Digest;
  readonly unitId: UnitID;
  readonly export: string;
  readonly contract: import("../index.js").ContractRef;
}

export type InstallationID = string;

export interface Invocation {
  readonly id: string;
  readonly origin: Origin;
  readonly parent?: string;
  readonly target: Target;
}

export type JSON = unknown;

export interface MethodDescriptor {
  readonly name: string;
  readonly kind: MethodKind;
  readonly target?: string;
  readonly description: string;
  readonly input: Value;
  readonly output: Value;
  readonly stream?: Value;
}

export const MethodKindValues = Object.freeze(["query", "command"] as const);
export type MethodKind = (typeof MethodKindValues)[number];

export type Origin = string;

export interface Problem {
  readonly code: string;
  readonly message: string;
}

export interface Refusal {
  readonly code: string;
  readonly message: string;
}

export interface Target {
  readonly scope: string;
  readonly reference: string;
}

export type UnitID = string;

export type Value = unknown;

export interface callParams {
  readonly handle: string;
  readonly member: string;
  readonly input: JSON;
  readonly commandID?: string;
  readonly stream?: string;
  readonly invocation?: Invocation;
}

export interface cancelMessage {
  readonly method: string;
  readonly params: cancelParams;
}

export interface cancelParams {
  readonly id: string;
}

export interface chunkParams {
  readonly stream: string;
  readonly value: JSON;
}

export interface description {
  readonly protocol: import("../index.js").Digest;
  readonly maxFrameBytes: import("../json.js").JSONNumber;
  readonly unit: string;
  readonly exports: Readonly<Record<string, string>>;
  readonly imports: Readonly<Record<string, string>>;
}

export interface failureMessage {
  readonly id: string;
  readonly error: Problem;
}

export interface hello {
  readonly protocol: import("../index.js").Digest;
  readonly maxFrameBytes: import("../json.js").JSONNumber;
}

export interface offered {
  readonly handle: string;
  readonly source: ExportRef;
  readonly valueContract?: import("../index.js").ContractRef;
}

export interface preparation {
  readonly imports: Readonly<Record<string, readonly offered[]>>;
}

export interface refusalMessage {
  readonly id: string;
  readonly refusal: Refusal;
}

export interface requestMessage {
  readonly id: string;
  readonly method: string;
  readonly params: Value;
}

export interface resultMessage {
  readonly id: string;
  readonly result: Value;
}
