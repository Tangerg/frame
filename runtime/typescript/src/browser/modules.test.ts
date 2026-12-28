import { describe, expect, it, vi } from "vitest";
import { createHash } from "node:crypto";
import { Lifetime, type Cleanup } from "@frame/sdk";
import type { LocalPlan, PlannedUnit } from "../protocol.generated.js";
import { RealmModules } from "./modules";

const source = new TextEncoder().encode("export default {id:'preview',imports:{},exports:{},setup(){return {}}}");
const hash = (bytes: Uint8Array) => createHash("sha256").update(bytes).digest("hex");
const digest = hash(source);
function unit(path = "module.js", release = digest): PlannedUnit {
  return {
    source: { installationId: "documents", release, unitId: "preview" },
    configurationJson: "null",
    module: { path, digest },
    imports: [],
    exports: [],
  };
}
const plan = (unit: PlannedUnit): LocalPlan => ({ executionId: "execution", unit });

describe("Realm module ownership", () => {
  it("closes its owner when the lease reports closure", async () => {
    const closed = Promise.withResolvers<void>();
    const modules = new RealmModules(async () => ({ bytes: source, closed: closed.promise, close() {} }));
    const owner = new Lifetime("lease closure");
    const entry = unit();
    try {
      await modules.load(plan(entry), owner);
      closed.resolve();
      await Promise.resolve();
      expect(owner.closing).toBe(true);
    } finally {
      await owner.close();
    }
  });

  it("executes newly approved bytes at a reused artifact path", async () => {
    let bytes = new TextEncoder().encode("export default 'original bytes'");
    const modules = new RealmModules(async () => ({ bytes, close() {} }));
    const first = { ...unit("shared.js"), module: { path: "shared.js", digest: hash(bytes) } };
    const original = new Lifetime("original");
    expect((await modules.evaluate(plan(first), original)).default).toBe("original bytes");
    await original.close();

    bytes = new TextEncoder().encode("export default 'replacement bytes'");
    const next = {
      ...first,
      source: { ...first.source, installationId: "replacement" },
      module: { path: "shared.js", digest: hash(bytes) },
    };
    const replacement = new Lifetime("replacement");
    expect((await modules.evaluate(plan(next), replacement)).default).toBe("replacement bytes");
    await replacement.close();
  });

  it("captures the lease bytes before asynchronous hashing can mutate their source", async () => {
    const bytes = new TextEncoder().encode("export default 'captured before hash'");
    const entry = { ...unit(), module: { path: "mutable.js", digest: hash(bytes) } };
    const digest = crypto.subtle.digest.bind(crypto.subtle);
    const hashBytes = vi.spyOn(crypto.subtle, "digest").mockImplementation(async (algorithm, captured) => {
      bytes.fill(0);
      return digest(algorithm, captured);
    });
    const owner = new Lifetime("captured bytes");
    const modules = new RealmModules(async () => ({ bytes, close() {} }));
    try {
      expect((await modules.evaluate(plan(entry), owner)).default).toBe("captured before hash");
    } finally {
      hashBytes.mockRestore();
      await owner.close();
    }
  });

  it("shares the native identity across live artifact aliases and refuses an alias after retirement", async () => {
    const modules = new RealmModules(async () => ({ bytes: source, close() {} }));
    const first = unit("first.js");
    const second = { ...unit("second.js"), source: { ...first.source, installationId: "alias" } };
    const a = new Lifetime("first alias");
    const b = new Lifetime("second alias");
    expect(await modules.evaluate(plan(first), a)).toBe(await modules.evaluate(plan(second), b));
    await a.close();
    const retained = new Lifetime("retained alias");
    expect(await modules.evaluate(plan(first), retained)).toBe(await modules.evaluate(plan(second), b));
    await retained.close();
    await b.close();
    const later = new Lifetime("retired alias");
    const third = { ...unit("third.js"), source: { ...first.source, installationId: "third" } };
    await expect(modules.evaluate(plan(third), later)).rejects.toMatchObject({ code: "reload_required" });
    await later.close();
  });

  it("refuses bytes that do not match the Host-approved digest", async () => {
    const close = vi.fn();
    const modules = new RealmModules(async () => ({
      bytes: new TextEncoder().encode("export default 'unapproved'"),
      close,
    }));
    const owner = new Lifetime("plaintext");
    await expect(modules.evaluate(plan(unit()), owner)).rejects.toMatchObject({ code: "contract_mismatch" });
    await owner.close();
    expect(close).toHaveBeenCalledOnce();
  });

  it("asks for another page with the cause of a failed evaluation", async () => {
    const bytes = new TextEncoder().encode("throw new Error('this page has no canvas')");
    const modules = new RealmModules(async () => ({ bytes, close() {} }));
    const owner = new Lifetime("failing");
    const entry = { ...unit(), module: { path: "failing.js", digest: hash(bytes) } };
    await expect(modules.evaluate(plan(entry), owner)).rejects.toMatchObject({
      code: "reload_required",
      message: expect.stringContaining("Error: this page has no canvas"),
    });
    await owner.close();
  });

  it.each(["export const unit = {}", "export default { id: 'preview' }"])(
    "loads no unit from a module with %s",
    async (text) => {
      const bytes = new TextEncoder().encode(text);
      const modules = new RealmModules(async () => ({ bytes, close() {} }));
      const owner = new Lifetime("other module");
      const entry = { ...unit(), module: { path: "other.js", digest: hash(bytes) } };
      await expect(modules.load(plan(entry), owner)).rejects.toMatchObject({
        code: "contract_mismatch",
        message: "the default export of the module other.js is not a unit",
      });
      await owner.close();
    },
  );

  it("evaluates once and retires only after every actual lease releases", async () => {
    const close = vi.fn();
    const modules = new RealmModules(async () => ({ bytes: source, close }));
    const first = new Lifetime("first");
    const second = new Lifetime("second");
    const entry = unit();
    expect(await modules.load(plan(entry), first)).toBe(await modules.load(plan(entry), second));
    await first.close();
    expect(close).toHaveBeenCalledOnce();
    await second.close();
    const next = new Lifetime("replacement");
    await expect(modules.load(plan(entry), next)).rejects.toMatchObject({ code: "reload_required" });
    await next.close();
  });

  it("requires a new Realm for a release replacement even when the entry path changed", async () => {
    const open = vi.fn(async () => ({ bytes: source, close() {} }));
    const modules = new RealmModules(open);
    const first = new Lifetime("first");
    const entry = unit();
    await modules.load(plan(entry), first);
    const replacement = unit("other.js", "b".repeat(64));
    const next = new Lifetime("next");
    await expect(modules.load(plan(replacement), next)).rejects.toMatchObject({ code: "reload_required" });
    expect(open).toHaveBeenCalledOnce();
    await first.close();
    await next.close();
  });

  it("accepts late lease evidence without replaying failed cleanup", async () => {
    let confirmation!: Cleanup;
    const close = vi.fn((released: Cleanup) => {
      confirmation = released;
      return { status: "unconfirmed" as const };
    });
    const modules = new RealmModules(async () => ({ bytes: source, close }));
    const owner = new Lifetime("owner");
    const entry = unit();
    await modules.load(plan(entry), owner);
    expect((await owner.close()).status).toBe("unconfirmed");
    confirmation.confirmReleased("lease endpoint confirmed the original closure");
    expect((await owner.wait()).status).toBe("released");
    expect(close).toHaveBeenCalledOnce();
    const next = new Lifetime("next");
    await expect(modules.load(plan(entry), next)).rejects.toMatchObject({ code: "reload_required" });
    await next.close();
  });

  it("releases execution leases while Realm-owned ESM is pending and refuses late exports", async () => {
    const started = Promise.withResolvers<void>();
    const resume = Promise.withResolvers<void>();
    const key = `frameEvaluation${crypto.randomUUID().replaceAll("-", "")}`;
    vi.stubGlobal(key, { start: started.resolve, resume: resume.promise });
    const bytes = new TextEncoder().encode(
      `globalThis["${key}"].start(); await globalThis["${key}"].resume; export default {id:'preview',imports:{},exports:{},setup(){return {}}}`,
    );
    const url = "data:text/javascript;base64," + Buffer.from(bytes).toString("base64");
    const close = vi.fn();
    const modules = new RealmModules(async () => ({ bytes, close }));
    const owner = new Lifetime("evaluating");
    const entry = { ...unit(), module: { path: "pending.js", digest: hash(bytes) } };
    const loading = owner.run(() => modules.load(plan(entry), owner)).catch((error: unknown) => error);
    try {
      await started.promise;
      expect((await owner.close()).status).toBe("released");
      expect(close).toHaveBeenCalledOnce();
      expect(await loading).toBe(owner.signal.reason);
    } finally {
      resume.resolve();
      await import(/* @vite-ignore */ url);
      vi.unstubAllGlobals();
    }
  });

  it("joins an in-flight acquisition and releases a lease that arrives after cancellation", async () => {
    const pending = Promise.withResolvers<{ bytes: Uint8Array<ArrayBuffer>; close(): void }>();
    const close = vi.fn();
    const modules = new RealmModules(() => pending.promise);
    const owner = new Lifetime("acquiring");
    const entry = unit();
    const loading = owner.run(() => modules.load(plan(entry), owner)).catch((error: unknown) => error);
    let closed = false;
    const retiring = owner.close().then((outcome) => {
      closed = true;
      return outcome;
    });
    await Promise.resolve();
    expect(closed).toBe(false);
    pending.resolve({ bytes: source, close });
    expect((await retiring).status).toBe("released");
    expect(close).toHaveBeenCalledOnce();
    expect(await loading).toMatchObject({ code: "closed" });
  });
});
