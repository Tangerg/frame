import { defineUnit, type Event, type Point, type Service } from "@frame/sdk";
import { Lifetime } from "@frame/sdk/lifetime";
import { connectAuthor } from "@frame/sdk/browser/author";
import * as browser from "@frame/sdk/browser";
import { PROTOCOL } from "@frame/sdk/protocol";
import { parseJSON } from "@frame/sdk/json";

if (![defineUnit, Lifetime, browser.connectRealm, connectAuthor].every((v) => typeof v === "function") || !PROTOCOL)
  throw new Error("broken public entry");
for (const internal of ["Runtime", "HTTPControl", "ControlPump", "RealmModules"])
  if (Object.hasOwn(browser, internal)) throw new Error("private browser implementation exported: " + internal);
const runtimePath = "@frame/sdk/dist/browser/runtime.js";
await import(runtimePath).then(
  () => {
    throw new Error("private browser runtime can be imported");
  },
  (error: { code?: string }) => {
    if (error.code !== "ERR_PACKAGE_PATH_NOT_EXPORTED") throw error;
  },
);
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
)
  throw new Error("broken scoped borrowing");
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

type RemoteAdapter = import("@frame/sdk/browser").RealmOptions["remote"];
const scalarProxy: RemoteAdapter = () => 0;
const booleanProxy: RemoteAdapter = () => false;
// @ts-expect-error Only the Host may admit an absent provider.
const missingProxy: RemoteAdapter = () => undefined;
// @ts-expect-error A selected provider requires an implementation.
const nullProxy: RemoteAdapter = () => null;
void [scalarProxy, booleanProxy, missingProxy, nullProxy];
