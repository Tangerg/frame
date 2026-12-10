import { describe, expect, it, vi } from "vitest";
import { Lifetime } from "../index.js";
import type { ReadyReport, UseGrant } from "../protocol.generated.js";
import { HTTPControl } from "./http.js";

const authority = { id: "host", epoch: "1" };
const realm = "realm";
const execution = { id: "execution", generation: "1" };
const ready: ReadyReport = { operationId: "ready", authority, realm, execution, objects: [] };
const grant: UseGrant = {
  operationId: "acquire",
  id: "use",
  approvalToken: "approval",
  authority,
  realm,
  execution,
  scopeId: "scope",
  scopeGeneration: "1",
  objects: [],
};

function transport(body: unknown) {
  const lifetime = new Lifetime("control response validation");
  const fetch = vi.fn<typeof globalThis.fetch>(async () => Response.json(body));
  const control = new HTTPControl({
    endpoint: "https://example.invalid/control",
    credential: "realm-secret",
    maximumMessageBytes: 4096,
    lifetime,
    fetch,
  });
  return { control, lifetime, fetch };
}

describe("control endpoint admission", () => {
  it.each(["http://control.example/control", "http://10.0.0.1/control", "file:///control"])(
    "refuses %s, which would expose the realm credential",
    (endpoint) => {
      expect(
        () =>
          new HTTPControl({
            endpoint,
            credential: "realm-secret",
            maximumMessageBytes: 4096,
            lifetime: new Lifetime("plaintext control"),
            fetch: vi.fn<typeof globalThis.fetch>(),
          }),
      ).toThrow(TypeError);
    },
  );
});

describe("control response admission", () => {
  it.each([{}, false, [], "accepted"])("refuses a malformed validation acknowledgement %j", async (body) => {
    const f = transport(body);
    await expect(f.control.validateUse(grant)).rejects.toMatchObject({ code: "unavailable" });
    await f.lifetime.close();
  });

  const foreignPublication = {
    decision: "accepted",
    publication: { id: "foreign", operationId: "ready", revision: "1", object: { objectId: "object" } },
  };

  it.each([
    null,
    {},
    { decision: "published" },
    { decision: "accepted", publication: null },
    { decision: "accepted", problem: 1 },
    { decision: "accepted", extra: true },
    foreignPublication,
  ])("keeps a malformed ready or withdrawal result unknown: %j", async (body) => {
    const f = transport(body);
    await expect(f.control.ready(ready)).rejects.toMatchObject({ code: "outcome_unknown" });
    await expect(f.control.withdraw({ authority, operationId: "publish" })).rejects.toMatchObject({
      code: "outcome_unknown",
    });
    expect(f.fetch).toHaveBeenCalledTimes(2);
    await f.lifetime.close();
  });

  it("does not confirm snapshot release from an arbitrary success body", async () => {
    const f = transport({});
    await expect(f.control.closeSnapshot("original-snapshot")).rejects.toMatchObject({ code: "outcome_unknown" });
    await f.lifetime.close();
  });

  it.each([
    { authority, realm, revision: "0", plans: null, fences: [] },
    { authority, realm, revision: "0", plans: [], fences: [{ scopeId: "scope" }] },
    { authority: { ...authority, epoch: 1 }, realm, revision: "0", plans: [], fences: [] },
  ])("rejects malformed nested poll fields: %j", async (body) => {
    const f = transport(body);
    await expect(f.control.poll({})).rejects.toMatchObject({ code: "unavailable" });
    await f.lifetime.close();
  });

  it("accepts the declared replies without creating a second domain decision", async () => {
    for (const decision of ["accepted", "rejected", "unknown"] as const) {
      const f = transport({ decision });
      const result = await f.control.ready(ready);
      expect(result).toEqual({ decision });
      expect(Object.isFrozen(result)).toBe(true);
      await f.lifetime.close();
    }
    const acknowledged = transport(null);
    await expect(acknowledged.control.validateUse(grant)).resolves.toBeUndefined();
    await expect(acknowledged.control.closeSnapshot("snapshot")).resolves.toBeUndefined();
    await acknowledged.lifetime.close();
    const polled = transport({ authority, realm, revision: "0", plans: [], fences: [] });
    await expect(polled.control.poll({})).resolves.toEqual({ authority, realm, revision: "0", plans: [], fences: [] });
    await polled.lifetime.close();
  });
});
