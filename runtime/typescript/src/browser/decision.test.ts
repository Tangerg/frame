import { expect, it, vi } from "vitest";
import { contribution, defineUnit, FrameError, Lifetime } from "@frame/sdk";
import type { PublicationResult } from "../protocol.generated.js";
import { ControlChannel } from "./control.js";
import { ReadySubmission } from "./preparation.js";
import { additions, authority, fixture, plan, realm, unit } from "./runtime.test.fixture.js";

function publicationFixture() {
  const setup = vi.fn(() => ({ additions: contribution({ title: "base" }, { value: "base" }) }));
  const contributor = defineUnit({ id: "contributor", imports: {}, exports: { additions }, setup });
  const approved = plan(
    "decisions",
    unit("contributor", "contributor", [{ name: "additions", contract: additions.ref }]),
  );
  return { ...fixture({ contributor }), approved, setup };
}

it.each([
  { name: "rejected", decision: "rejected" },
  { name: "unknown", decision: "unknown" },
  { name: "accepted with refusal", decision: "accepted", problem: "refused" },
] as const)("retains a publication when a $name acknowledgement also claims acceptance", async (scenario) => {
  const f = publicationFixture();
  await f.runtime.prepare(f.approved);
  let accepted: PublicationResult | undefined;
  vi.mocked(f.control.publish).mockImplementation(async (request) => {
    accepted = {
      decision: "accepted",
      publication: { id: "publication", operationId: request.operationId, revision: "1", object: request.object },
    };
    return {
      ...accepted,
      decision: scenario.decision,
      ...("problem" in scenario ? { problem: scenario.problem } : {}),
    };
  });
  const publication = await f.runtime.publish(
    f.approved.execution,
    additions,
    "dynamic",
    { title: "dynamic" },
    { value: "retained" },
  );
  try {
    expect(publication.outcome.decision).toBe("unknown");
    expect(publication.outcome.publication).toBeUndefined();
    vi.mocked(f.control.publication).mockResolvedValue(accepted!);
    expect((await publication.observe()).decision).toBe("accepted");
    expect((await publication.withdraw()).decision).toBe("accepted");
  } finally {
    await f.runtime.close();
  }
});

it("releases undispatched Ready work and retains an uncertain dispatch on a local failure", async () => {
  const f = fixture({});
  const channel = new ControlChannel(authority, f.control);
  const report = { operationId: "ready", authority, realm, execution: { id: "view", generation: "1" }, objects: [] };
  const closed = new Lifetime("never sent");
  await closed.close();
  await expect(new ReadySubmission(report, closed).submit(channel)).rejects.toMatchObject({ code: "closed" });
  expect(f.control.ready).not.toHaveBeenCalled();

  const sent = new Lifetime("sent");
  const submission = new ReadySubmission(report, sent);
  vi.mocked(f.control.ready).mockRejectedValueOnce(new FrameError("capacity", "local failure"));
  await expect(submission.submit(channel)).rejects.toMatchObject({ code: "outcome_unknown" });
  expect(sent.closing).toBe(false);
  await submission.submit(channel);
  expect(f.control.ready).toHaveBeenCalledTimes(2);
  await sent.close();
  await f.runtime.close();
});
