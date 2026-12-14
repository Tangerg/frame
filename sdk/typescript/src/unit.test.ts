import { expect, it } from "vitest";
import { Service } from "./contracts.js";
import { Lifetime } from "./lifetime.js";
import { defineUnit, type Setup } from "./unit.js";

it("keeps the class instance that owns setup's private state", async () => {
  const answer = new Service<number>({
    name: "example.answer",
    version: "1",
    digest: "a".repeat(64),
    mode: "native",
    kind: "service",
  });
  class Definition {
    readonly id = "stateful";
    readonly imports = {};
    readonly exports = { answer };
    readonly #answer = 40;

    setup({ configuration }: Setup<Record<string, never>>) {
      return { answer: this.#answer + Number(configuration) };
    }
  }
  const unit = defineUnit(new Definition());
  const lifetime = new Lifetime("class setup");
  try {
    const setup = unit.setup;
    expect(await setup({ imports: {}, configuration: 2, lifetime })).toEqual({ answer: 42 });
  } finally {
    await lifetime.close();
  }
});
