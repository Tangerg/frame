import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { parseJSON, stringifyJSON } from "@frame/sdk/json";
import { LifetimeProvider, useLifetime } from "@frame/sdk/react";
import {
  Capability,
  MethodKindValues,
  admitCallerInvocation,
  compareTokens,
  digestJSON,
  exactFields,
  serve,
  type CapabilityDescriptor,
  type ExportRef,
  type Invocation,
  type MethodKind,
  type ProcessErrorCode,
  type Provider,
} from "@frame/sdk/node";

// An external author takes the protocol from its own descriptor, not from
// files inside the installed package.
const { protocol } = JSON.parse(await readFile(new URL("./service.json", import.meta.url), "utf8"));
const publishedShape = { b: 2, a: 1 };
exactFields(publishedShape, ["a"], ["b"]);
assert.throws(() => exactFields(publishedShape, ["a"]));
assert.equal(digestJSON(publishedShape), "43258cff783fe7036d8a43033f830adfc60ec037382473548ac742b888292777");
assert.ok(compareTokens("\u{10000}", "\uE000") > 0);
if (!LifetimeProvider || ![useLifetime, serve].every((v) => typeof v === "function"))
  throw new Error("broken optional entry");
const enumSchema = '{"enum":[1,1.0,1e0]}';
const enumContract = new Capability({
  protocol,
  reference: "package.repeated-enum",
  methods: [{ name: "read", kind: "query", description: "", input: parseJSON(enumSchema), output: true }],
});
const descriptor: CapabilityDescriptor = enumContract.descriptor;
const kind: MethodKind = descriptor.methods[0]!.kind;
assert.ok(MethodKindValues.includes(kind));
// @ts-expect-error Only published method kinds can be called.
const invalidKind: MethodKind = "foreign";
// @ts-expect-error Process errors carry protocol codes. A business refusal has its own vocabulary.
const invalidCode: ProcessErrorCode = "quota_exhausted";
function selected(provider: Provider<typeof enumContract>): ExportRef {
  const contract = provider.source.contract;
  assert.ok(contract.digest);
  // @ts-expect-error The granted reference belongs to the Host.
  provider.source.contract.name = "rewritten";
  return provider.source;
}
void [invalidKind, invalidCode, selected];
const enumMethod = enumContract.method("read");
if (stringifyJSON(enumMethod.descriptor.input) !== enumSchema) throw new Error("rewritten enum descriptor");
if (stringifyJSON(enumMethod.admitInput(parseJSON("1.00"))) !== "1.00") throw new Error("lost admitted numeric lexeme");
const boundaryContract = new Capability({
  protocol,
  reference: "package.word-boundary",
  methods: [
    {
      name: "read",
      kind: "query",
      description: "",
      input: { type: "object", patternProperties: { "\\B": false } },
      output: { type: "string", pattern: "\\B$" },
    },
  ],
});
const boundaryMethod = boundaryContract.method("read");
boundaryMethod.admitInput({ "a😀a": 1 });
assert.throws(() => boundaryMethod.admitInput({ aa: 1 }));
boundaryMethod.admitOutput("a😀");
assert.throws(() => boundaryMethod.admitOutput("😀a"));

const exactDescriptor = `{"protocol":"${protocol}","reference":"package.read","methods":[{"name":"read","kind":"query","description":"","input":{"const":9007199254740993},"output":true}]}`;
const fromText = new Capability(exactDescriptor);
const read = fromText.method("read");
read.admitInput(9007199254740993n);
assert.throws(() => read.admitInput(9007199254740992n));
assert.throws(() => new Capability(exactDescriptor.replace('"input":', '"input":true,"input":')));
const evidence = { id: "request", origin: "caller", target: { scope: "account", reference: "a" } };
const caller: Invocation = admitCallerInvocation(parseJSON(stringifyJSON(evidence)));
assert.deepEqual(caller, evidence);
assert.throws(() => admitCallerInvocation({ ...caller, parent: caller.id }));
assert.throws(() => admitCallerInvocation({ ...caller, target: { scope: "account" } }));
