import type { ContractRef } from "@frame/sdk";
import { connectAuthor } from "@frame/runtime/browser/author";
import * as browser from "@frame/runtime/browser";
import { PROTOCOL, decodeProtocolValue } from "@frame/runtime/protocol";

if (![browser.connectRealm, connectAuthor].every((v) => typeof v === "function") || !PROTOCOL) {
  throw new Error("broken host entry");
}
const reference: ContractRef = decodeProtocolValue("ContractRef", {
  name: "external.value",
  version: "1",
  digest: "a".repeat(64),
  kind: "service",
  mode: "native",
});
if (reference.name !== "external.value") throw new Error("broken projected reference");
for (const internal of ["Runtime", "HTTPControl", "ControlPump", "RealmModules"]) {
  if (Object.hasOwn(browser, internal)) throw new Error("private browser implementation exported: " + internal);
}
const runtimePath = "@frame/runtime/dist/browser/runtime.js";
await import(runtimePath).then(
  () => {
    throw new Error("private browser runtime can be imported");
  },
  (error: { code?: string }) => {
    if (error.code !== "ERR_PACKAGE_PATH_NOT_EXPORTED") throw error;
  },
);

type RemoteAdapter = import("@frame/runtime/browser").RealmOptions["remote"];
const scalarProxy: RemoteAdapter = () => 0;
const booleanProxy: RemoteAdapter = () => false;
// @ts-expect-error Only the Host may admit an absent provider.
const missingProxy: RemoteAdapter = () => undefined;
// @ts-expect-error A selected provider requires an implementation.
const nullProxy: RemoteAdapter = () => null;
void [scalarProxy, booleanProxy, missingProxy, nullProxy];
