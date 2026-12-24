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
export const PROCESS_PROTOCOL = "e00e362d007f3fc147d65479f870b04d948a8c3d9beb5130ef2cb4c09eedd9c7";
export const FRAME_DELIMITER = "\n";
export const MAX_REQUEST_SEQUENCE = 18446744073709551615n;
export const WRITE_CAPACITY = 256;
export const ACKNOWLEDGED = true;

import { ContractKindValues, ContractModeValues, validDigest } from "../index.js";

import { compareJSONNumbers, isJSONInteger, isJSONNumber, isJSONObject } from "../json.js";

type WireCheck = (value: unknown) => true | string;

function wireInteger(value: unknown, minimum: bigint, maximum: bigint): true | string {
  return isJSONNumber(value) && isJSONInteger(value) &&
    compareJSONNumbers(value, minimum) >= 0 && compareJSONNumbers(value, maximum) <= 0 ||
    " is not an integer from " + minimum + " to " + maximum;
}

function wireObject(fields: readonly [name: string, check: WireCheck, optional?: "optional"][]): WireCheck {
  const names = new Set(fields.map(([name]) => name));
  return (value) => {
    if (value === null || typeof value !== "object" || Array.isArray(value)) return " is not an object";
    const unknown = Object.keys(value).find((name) => !names.has(name));
    if (unknown !== undefined) return "/" + unknown + " is not known";
    const record = value as Record<string, unknown>;
    for (const [name, check, optional] of fields) {
      const member = Object.hasOwn(record, name) ? record[name] : undefined;
      const result = member !== undefined ? check(member) : optional === "optional" || " is missing";
      if (result !== true) return "/" + name + result;
    }
    return true;
  };
}

function wireArray(value: unknown, check: WireCheck, length?: number): true | string {
  if (!Array.isArray(value)) return " is not an array";
  if (length !== undefined && value.length !== length) return " does not have " + length + " items";
  for (let index = 0; index < value.length; index++) {
    const result = check(value[index]);
    if (result !== true) return "/" + index + result;
  }
  return true;
}

function wireMap(value: unknown, check: WireCheck): true | string {
  if (!isJSONObject(value)) return " is not an object";
  for (const key of Object.keys(value)) {
    const result = check(value[key]);
    if (result !== true) return "/" + key + result;
  }
  return true;
}

const CapabilityDescriptorCheck = wireObject([
  ["protocol", (member) => typeof member === "string" || " is not a string"],
  ["reference", (member) => typeof member === "string" || " is not a string"],
  ["methods", (member) => wireArray(member, (item) => MethodDescriptorCheck(item))],
]);

function ContractKindCheck(value: unknown): true | string {
  return ContractKindValues.includes(value as import("../index.js").ContractKind) || " is not one of " + ContractKindValues.join(", ");
}

function ContractModeCheck(value: unknown): true | string {
  return ContractModeValues.includes(value as import("../index.js").ContractMode) || " is not one of " + ContractModeValues.join(", ");
}

const ContractRefCheck = wireObject([
  ["name", (member) => typeof member === "string" || " is not a string"],
  ["version", (member) => typeof member === "string" || " is not a string"],
  ["digest", (member) => DigestCheck(member)],
  ["kind", (member) => ContractKindCheck(member)],
  ["mode", (member) => ContractModeCheck(member)],
]);

function DigestCheck(value: unknown): true | string {
  return value === "" || validDigest(value) || " is not a digest";
}

const ExportRefCheck = wireObject([
  ["installationId", (member) => InstallationIDCheck(member)],
  ["release", (member) => DigestCheck(member)],
  ["unitId", (member) => UnitIDCheck(member)],
  ["export", (member) => typeof member === "string" || " is not a string"],
  ["contract", (member) => ContractRefCheck(member)],
]);

function InstallationIDCheck(value: unknown): true | string {
  return typeof value === "string" || " is not a string";
}

const InvocationCheck = wireObject([
  ["id", (member) => typeof member === "string" || " is not a string"],
  ["origin", (member) => OriginCheck(member)],
  ["parent", (member) => typeof member === "string" || " is not a string", "optional"],
  ["target", (member) => TargetCheck(member)],
]);

function JSONCheck(value: unknown): true | string {
  return value !== undefined || " is undefined";
}

const MethodDescriptorCheck = wireObject([
  ["name", (member) => typeof member === "string" || " is not a string"],
  ["kind", (member) => MethodKindCheck(member)],
  ["target", (member) => typeof member === "string" || " is not a string", "optional"],
  ["description", (member) => typeof member === "string" || " is not a string"],
  ["input", (member) => ValueCheck(member)],
  ["output", (member) => ValueCheck(member)],
  ["stream", (member) => ValueCheck(member), "optional"],
]);

function MethodKindCheck(value: unknown): true | string {
  return MethodKindValues.includes(value as MethodKind) || " is not one of " + MethodKindValues.join(", ");
}

function OriginCheck(value: unknown): true | string {
  return typeof value === "string" || " is not a string";
}

const ProblemCheck = wireObject([
  ["code", (member) => typeof member === "string" || " is not a string"],
  ["message", (member) => typeof member === "string" || " is not a string"],
]);

const RefusalCheck = wireObject([
  ["code", (member) => typeof member === "string" || " is not a string"],
  ["message", (member) => typeof member === "string" || " is not a string"],
]);

const TargetCheck = wireObject([
  ["scope", (member) => typeof member === "string" || " is not a string"],
  ["reference", (member) => typeof member === "string" || " is not a string"],
]);

function UnitIDCheck(value: unknown): true | string {
  return typeof value === "string" || " is not a string";
}

function ValueCheck(value: unknown): true | string {
  return value !== undefined || " is undefined";
}

const callParamsCheck = wireObject([
  ["handle", (member) => typeof member === "string" || " is not a string"],
  ["member", (member) => typeof member === "string" || " is not a string"],
  ["input", (member) => JSONCheck(member)],
  ["commandID", (member) => typeof member === "string" || " is not a string", "optional"],
  ["stream", (member) => typeof member === "string" || " is not a string", "optional"],
  ["invocation", (member) => InvocationCheck(member), "optional"],
]);

const cancelMessageCheck = wireObject([
  ["method", (member) => typeof member === "string" || " is not a string"],
  ["params", (member) => cancelParamsCheck(member)],
]);

const cancelParamsCheck = wireObject([
  ["id", (member) => typeof member === "string" || " is not a string"],
]);

const chunkParamsCheck = wireObject([
  ["stream", (member) => typeof member === "string" || " is not a string"],
  ["value", (member) => JSONCheck(member)],
]);

const descriptionCheck = wireObject([
  ["protocol", (member) => DigestCheck(member)],
  ["maxFrameBytes", (member) => wireInteger(member, -9223372036854775808n, 9223372036854775807n)],
  ["unit", (member) => typeof member === "string" || " is not a string"],
  ["exports", (member) => wireMap(member, (item) => typeof item === "string" || " is not a string")],
  ["imports", (member) => wireMap(member, (item) => typeof item === "string" || " is not a string")],
]);

const failureMessageCheck = wireObject([
  ["id", (member) => typeof member === "string" || " is not a string"],
  ["error", (member) => ProblemCheck(member)],
]);

const helloCheck = wireObject([
  ["protocol", (member) => DigestCheck(member)],
  ["maxFrameBytes", (member) => wireInteger(member, -9223372036854775808n, 9223372036854775807n)],
]);

const offeredCheck = wireObject([
  ["handle", (member) => typeof member === "string" || " is not a string"],
  ["source", (member) => ExportRefCheck(member)],
  ["valueContract", (member) => ContractRefCheck(member), "optional"],
]);

const preparationCheck = wireObject([
  ["imports", (member) => wireMap(member, (item) => wireArray(item, (item) => offeredCheck(item)))],
]);

const refusalMessageCheck = wireObject([
  ["id", (member) => typeof member === "string" || " is not a string"],
  ["refusal", (member) => RefusalCheck(member)],
]);

const requestMessageCheck = wireObject([
  ["id", (member) => typeof member === "string" || " is not a string"],
  ["method", (member) => typeof member === "string" || " is not a string"],
  ["params", (member) => ValueCheck(member)],
]);

const resultMessageCheck = wireObject([
  ["id", (member) => typeof member === "string" || " is not a string"],
  ["result", (member) => JSONCheck(member)],
]);

export interface Messages {
  readonly call: callParams;
  readonly cancel: cancelMessage;
  readonly cancelled: cancelParams;
  readonly capability: CapabilityDescriptor;
  readonly chunk: chunkParams;
  readonly contract: import("../index.js").ContractRef;
  readonly description: description;
  readonly failure: failureMessage;
  readonly grant: offered;
  readonly hello: hello;
  readonly invocation: Invocation;
  readonly preparation: preparation;
  readonly problem: Problem;
  readonly refusal: Refusal;
  readonly refused: refusalMessage;
  readonly request: requestMessage;
  readonly result: resultMessage;
  readonly source: ExportRef;
  readonly target: Target;
}

const wireChecks: Readonly<Record<keyof Messages, WireCheck>> = {
  ["call"]: callParamsCheck,
  ["cancel"]: cancelMessageCheck,
  ["cancelled"]: cancelParamsCheck,
  ["capability"]: CapabilityDescriptorCheck,
  ["chunk"]: chunkParamsCheck,
  ["contract"]: ContractRefCheck,
  ["description"]: descriptionCheck,
  ["failure"]: failureMessageCheck,
  ["grant"]: offeredCheck,
  ["hello"]: helloCheck,
  ["invocation"]: InvocationCheck,
  ["preparation"]: preparationCheck,
  ["problem"]: ProblemCheck,
  ["refusal"]: RefusalCheck,
  ["refused"]: refusalMessageCheck,
  ["request"]: requestMessageCheck,
  ["result"]: resultMessageCheck,
  ["source"]: ExportRefCheck,
  ["target"]: TargetCheck,
};

export function decodeMessage<K extends keyof Messages>(name: K, value: unknown): Messages[K] {
  const result = wireChecks[name](value);
  if (result !== true) throw new TypeError(name + result);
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
  readonly result: JSON;
}
