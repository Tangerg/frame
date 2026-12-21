import { expect, it } from "vitest";
import { validName, validDigest } from "./index";
import { Service } from "./contracts";
import { defineUnit } from "./unit";
import { MAX_NAME_BYTES, type ContractRef } from "./author.generated";

const reference: ContractRef = {
  name: "example.value",
  version: "1",
  digest: "a".repeat(64),
  kind: "service",
  mode: "native",
};

it.each([
  "",
  "two words",
  "line\nbreak",
  "control\u0000character",
  "\ud800",
  "a".repeat(MAX_NAME_BYTES + 1),
  "界".repeat(Math.floor(MAX_NAME_BYTES / 3) + 1),
])("rejects names outside the Go owner's profile: %j", (name) => {
  expect(validName(name)).toBe(false);
  expect(() => new Service({ ...reference, name })).toThrow();
  expect(() => new Service({ ...reference, version: name })).toThrow();
  const service = new Service<number>(reference);
  expect(() => defineUnit({ id: name, imports: {}, exports: {}, setup: () => ({}) })).toThrow();
  expect(() => defineUnit({ id: "unit", imports: { [name]: service }, exports: {}, setup: () => ({}) })).toThrow();
  expect(() =>
    defineUnit({ id: "unit", imports: {}, exports: { [name]: service }, setup: () => ({ [name]: 1 }) }),
  ).toThrow();
});

it("exports the identity rules used by contracts", () => {
  expect(validName("界".repeat(85) + "x")).toBe(true);
  expect(validName(undefined)).toBe(false);
  expect(validDigest(reference.digest)).toBe(true);
  expect(validDigest(reference.digest.toUpperCase())).toBe(false);
  expect(validDigest(null)).toBe(false);
});

it.each(["a".repeat(MAX_NAME_BYTES), "界".repeat(Math.floor(MAX_NAME_BYTES / 3)), "\ufeffcontract", "😀"])(
  "preserves admitted Unicode identities: %j",
  (name) => {
    expect(new Service({ ...reference, name }).ref.name).toBe(name);
    expect(defineUnit({ id: name, imports: {}, exports: {}, setup: () => ({}) }).id).toBe(name);
  },
);

it("retains only the published reference fields in the captured contract", () => {
  const source = {
    ...reference,
    get internal() {
      throw new Error("private field");
    },
  };
  const service = new Service(source);
  source.version = "changed";
  expect(service.ref).toStrictEqual(reference);
  expect(Object.isFrozen(service.ref)).toBe(true);
});
