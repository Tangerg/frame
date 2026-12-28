import { defineUnit, Service, type ContractRef, type Event, type Point } from "@frame/sdk";
import { Lifetime } from "@frame/sdk/lifetime";
import * as browser from "@frame/sdk/browser";
import { parseJSON } from "@frame/sdk/json";

if (Object.hasOwn(browser, "connectRealm")) throw new Error("SDK exposes Realm execution");
const bytes = await browser.readResponseBytes(new Response("ok"), 2);
if (new TextDecoder().decode(bytes) !== "ok") throw new Error("broken browser response");
const reference: ContractRef = {
  name: "external.value",
  version: "1",
  digest: "a".repeat(64),
  kind: "service",
  mode: "native",
};
const value = new Service<number>(reference);
const unit = defineUnit({ id: "external", imports: {}, exports: { value }, setup: () => ({ value: 42 }) });
if (unit.exports.value !== value) throw new Error("broken native declaration");
for (const path of ["@frame/sdk/protocol", "@frame/sdk/browser/author", "@frame/sdk/dist/browser/runtime.js"]) {
  try {
    await import(path);
    throw new Error("host entry exposed by the SDK: " + path);
  } catch (error) {
    if ((error as { code?: string }).code !== "ERR_PACKAGE_PATH_NOT_EXPORTED") throw error;
  }
}
if (parseJSON("9007199254740993") !== 9007199254740993n) throw new Error("lost exact number");
const owner = new Lifetime("external resource owner");
let released = false;
const resource = await owner.acquire(
  "external resource",
  () => 42,
  (value) => {
    released = value === 42;
  },
);
if ((await resource.with((value) => value)) !== 42) throw new Error("broken resource borrowing");
if ((await resource.close()).status !== "released" || !released) throw new Error("broken resource release");
if (
  (await owner.withResource(
    "scoped resource",
    () => 7,
    () => {},
    (value) => value * 2,
  )) !== 14
) {
  throw new Error("broken scoped borrowing");
}
await owner.close();

function checkContracts(service: Service<string>, point: Point<string, number>, event: Event<number>) {
  // @ts-expect-error Published service declarations preserve their value type.
  const wrongService: Service<number> = service;
  // @ts-expect-error A point's metadata is distinct from its implementation.
  const wrongMetadata: Point<number, number> = point;
  // @ts-expect-error Event payloads remain typed after packing.
  const wrongEvent: Event<string> = event;
  void [wrongService, wrongMetadata, wrongEvent];
}
void checkContracts;
