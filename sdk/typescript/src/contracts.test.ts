import { expect, it } from "vitest";
import { validName, validDigest } from "./index";
import { Event, Point, Service } from "./contracts";
import { defineUnit } from "./unit";
import { MAX_NAME_BYTES, type ContractRef } from "./protocol.generated";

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
  expect(() =>
    defineUnit({ id: name, imports: {}, exports: {}, setup: () => ({}) }),
  ).toThrow();
  expect(() =>
    defineUnit({
      id: "unit",
      imports: { [name]: service },
      exports: {},
      setup: () => ({}),
    }),
  ).toThrow();
  expect(() =>
    defineUnit({
      id: "unit",
      imports: {},
      exports: { [name]: service },
      setup: () => ({ [name]: 1 }),
    }),
  ).toThrow();
});

it("exports the identity rules used by contracts", () => {
  expect(validName("界".repeat(85) + "x")).toBe(true);
  expect(validName(undefined)).toBe(false);
  expect(validDigest(reference.digest)).toBe(true);
  expect(validDigest(reference.digest.toUpperCase())).toBe(false);
  expect(validDigest(null)).toBe(false);
});

it.each([
  "a".repeat(MAX_NAME_BYTES),
  "界".repeat(Math.floor(MAX_NAME_BYTES / 3)),
  "\ufeffcontract",
  "😀",
])("preserves admitted Unicode identities: %j", (name) => {
  expect(new Service({ ...reference, name }).ref.name).toBe(name);
  expect(
    defineUnit({ id: name, imports: {}, exports: {}, setup: () => ({}) }).id,
  ).toBe(name);
});

it.each(["service", "point", "event"] as const)(
  "retains the exact %s identity captured before validation",
  (kind) => {
    let nameReads = 0;
    let kindReads = 0;
    const source: ContractRef = {
      ...reference,
      get name() {
        return ++nameReads === 1 ? "example.captured" : "";
      },
      get kind() {
        return ++kindReads === 1
          ? kind
          : kind === "event"
            ? "service"
            : "event";
      },
    };
    const contract =
      kind === "service"
        ? new Service(source)
        : kind === "point"
          ? new Point(source)
          : new Event(source);
    expect(contract.ref).toEqual({
      ...reference,
      name: "example.captured",
      kind,
    });
    expect({ nameReads, kindReads }).toEqual({ nameReads: 1, kindReads: 1 });
    expect(Object.isFrozen(contract.ref)).toBe(true);
  },
);
