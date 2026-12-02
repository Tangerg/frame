import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { parseJSON, stringifyJSON } from "@frame/sdk/json";
import { mount } from "@frame/sdk/react";
import {
  Capability,
  compareTokens,
  defineProcessUnit,
  digestJSON,
  exactFields,
  serve,
} from "@frame/sdk/node";

// An external author takes the protocol from its own descriptor, not from
// files inside the installed package.
const { protocol } = JSON.parse(
  await readFile(new URL("./service.json", import.meta.url), "utf8"),
);
const publishedShape = { b: 2, a: 1 };
exactFields(publishedShape, ["a"], ["b"]);
assert.throws(() => exactFields(publishedShape, ["a"]));
assert.equal(
  digestJSON(publishedShape),
  "43258cff783fe7036d8a43033f830adfc60ec037382473548ac742b888292777",
);
assert.ok(compareTokens("\u{10000}", "\uE000") > 0);
if (![mount, defineProcessUnit, serve].every((v) => typeof v === "function"))
  throw new Error("broken optional entry");
const enumSchema = '{"enum":[1,1.0,1e0]}';
const enumContract = new Capability({
  protocol,
  reference: "package.repeated-enum",
  methods: [
    {
      name: "read",
      kind: "query",
      description: "",
      input: parseJSON(enumSchema),
      output: true,
    },
  ],
});
const enumMethod = enumContract.method("read");
if (stringifyJSON(enumMethod.descriptor.input) !== enumSchema)
  throw new Error("rewritten enum descriptor");
if (stringifyJSON(enumMethod.admitInput(parseJSON("1.00"))) !== "1.00")
  throw new Error("lost admitted numeric lexeme");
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
