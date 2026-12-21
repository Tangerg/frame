import { setImmediate } from "node:timers/promises";
import { expect } from "vitest";

export async function expectCollected(references: Record<string, WeakRef<object>>): Promise<void> {
  if (!global.gc) throw new Error("this required retention test needs Node --expose-gc");
  const entries = Object.entries(references);
  let remaining: string[] = [];
  for (let attempt = 0; attempt < 25; attempt++) {
    // WeakRef.deref keeps its target alive until the end of the current job.
    await setImmediate();
    global.gc();
    remaining = entries.filter(([, ref]) => ref.deref() !== undefined).map(([name]) => name);
    if (!remaining.length) break;
  }
  expect(remaining).toEqual([]);
}
