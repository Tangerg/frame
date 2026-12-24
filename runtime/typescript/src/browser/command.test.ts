import { expect, it } from "vitest";
import { Commands } from "./command.js";

it("names no command beyond the slots of the protocol", () => {
  const commands = new Commands();
  const taken = Array.from({ length: 2 ** 16 }, () => commands.take());
  expect(new Set(taken.map(({ slot }) => slot)).size).toBe(taken.length);
  expect(() => commands.take()).toThrow(expect.objectContaining({ code: "capacity" }));
  commands.release(taken[7]!);
  expect(commands.take()).toEqual({ slot: 7, turn: 2 });
});
