import { describe, expect, expectTypeOf, it } from "vitest";
import { readFileSync } from "node:fs";
import {
  ExactNumber,
  isJSONNumber,
  isJSONObject,
  parseJSON,
  canonicalJSON,
  captureJSONInput,
  stringifyJSON,
  prettyJSON,
  formatJSONText,
  compareJSONNumbers,
  equalJSON,
  isJSONInteger,
  cloneJSON,
  freezeJSON,
  projectNumber,
  projectNumbers,
  type JSONValue,
  type FrozenJSONValue,
  type ProjectedJSONValue,
} from "./json";

describe("feature JSON values", () => {
  it("distinguishes object members from number tokens and non-record values", () => {
    const plain = Object.create(null) as Record<string, unknown>;
    plain.__proto__ = "own";
    for (const value of [plain, parseJSON('{"constructor":1,"text":"0.1"}'), {}]) {
      expect(isJSONObject(value)).toBe(true);
    }
    for (const value of [parseJSON("0.50000000000000000001"), parseJSON("-0"), 2n, null, [], new Date(0), new Map()]) {
      expect(isJSONObject(value)).toBe(false);
    }
  });

  it("round-trips the same feature numeric corpus as the Go transport", () => {
    const source = readFileSync(new URL("../../../sdk/go/value/testdata/values.json", import.meta.url), "utf8").trim();
    const parsed = parseJSON(source);
    for (const value of [parsed, cloneJSON(parsed), freezeJSON(parsed)]) {
      expect(stringifyJSON(value)).toBe(source);
    }
  });
  it.each([
    "18446744073709551615",
    "-9223372036854775808",
    "9007199254740993",
    "1e20",
    "1e999999999",
    "0.1000000000000000000001",
    "9007199254740993.1",
    "1.0",
    "-0",
  ])("preserves the original numeric literal %s", (number) => {
    const text = `{"number":${number}}`;
    expect(stringifyJSON(parseJSON(text))).toBe(text);
  });
  it("uses bigint for wide integer values and retains ordinary primitives", () => {
    expect(parseJSON("18446744073709551615")).toBe(18446744073709551615n);
    expect(parseJSON("-9223372036854775808")).toBe(-9223372036854775808n);
    expect(parseJSON('{"id":"9007199254740993","value":0.25,"n":1,"unset":null}')).toEqual({
      id: "9007199254740993",
      value: 0.25,
      n: 1,
      unset: null,
    });
    expect(stringifyJSON({ revision: 18446744073709551615n, fraction: new ExactNumber("1.0") })).toBe(
      '{"revision":18446744073709551615,"fraction":1.0}',
    );
  });
  it.each(['{"n":1,"n":2}', '{"value":"\\ud800"}', "undefined", "[1,]", "/* no */ 1"])(
    "refuses ambiguous or malformed JSON %s",
    (text) => {
      expect(() => parseJSON(text)).toThrow(SyntaxError);
    },
  );
  it("preserves own __proto__ members without changing object prototypes", () => {
    const value = parseJSON('{"__proto__":{"n":18446744073709551615}}');
    expect(Object.getPrototypeOf(value)).toBe(Object.prototype);
    expect(stringifyJSON(value)).toBe('{"__proto__":{"n":18446744073709551615}}');
    const inherited = parseJSON('{"toString":1,"constructor":{"n":2}}') as Record<string, unknown>;
    expect(Object.hasOwn(inherited, "toString") && Object.hasOwn(inherited, "constructor")).toBe(true);
    expect(stringifyJSON(inherited)).toBe('{"toString":1,"constructor":{"n":2}}');
  });
  it("refuses unpaired surrogates it would otherwise encode", () => {
    expect(() => stringifyJSON({ value: "\ud800" })).toThrow(SyntaxError);
    expect(() => stringifyJSON({ ["\udc00"]: 1 })).toThrow(SyntaxError);
    expect(stringifyJSON({ ["\udc00"]: undefined, pair: "\ud83d\ude00" })).toBe('{"pair":"\ud83d\ude00"}');
  });
  it("encodes array indices independently of an overridden iterator", () => {
    const values = [1, 2];
    values[Symbol.iterator] = () => [3].values();
    expect(stringifyJSON(values)).toBe("[1,2]");
  });
  it("uses the captured numeric literal for comparisons, projection and encoding", () => {
    class DisplayNumber extends ExactNumber {
      override toString() {
        return "1";
      }
    }
    const value = new DisplayNumber("12.0");
    expect(stringifyJSON(value)).toBe("12.0");
    expect(compareJSONNumbers(value, 12)).toBe(0);
    expect(projectNumber(value)).toBe(12);
    const uninitialized = Object.create(ExactNumber.prototype);
    expect(isJSONNumber(uninitialized)).toBe(false);
    expect(() => stringifyJSON(uninitialized)).toThrow(TypeError);
  });
  it("admits only immutable primitive text for numeric evidence", () => {
    const text = Object("1.25");
    expect(() => new ExactNumber(text)).toThrow(TypeError);
    expect(() => parseJSON(text)).toThrow(TypeError);
    for (const literal of ["1.0", "1e999", "-0"]) {
      const parsed = parseJSON(literal);
      expect(parsed).toBeInstanceOf(ExactNumber);
      expect(ExactNumber.is(parsed)).toBe(true);
      expect(Object.isFrozen(parsed)).toBe(true);
      expect(stringifyJSON(parsed)).toBe(literal);
    }
  });
  it("refuses already rounded numbers and unsupported values before dispatch", () => {
    for (const value of [9007199254740992, Infinity, NaN, { fn: () => undefined }, new Map()]) {
      expect(() => stringifyJSON(value)).toThrow(TypeError);
    }
    expect(() => new ExactNumber("1 2")).toThrow(/EndOfFileExpected/);
    expect(() => new ExactNumber('"1"')).toThrow(TypeError);
    expect(() => new ExactNumber(" 1 ")).toThrow(TypeError);
    expect(() => JSON.stringify(new ExactNumber("1.0"))).toThrow(/stringifyJSON/);
    const cyclic: { self?: unknown } = {};
    cyclic.self = cyclic;
    expect(() => stringifyJSON(cyclic)).toThrow(/cyclic/);
    const holes: unknown[] = Array(3);
    holes[2] = null;
    expect(stringifyJSON({ optional: undefined, values: holes })).toBe('{"values":[null,null,null]}');
  });
});

describe("captured JSON values", () => {
  it("uses the date instant even when presentation methods are replaced", () => {
    const date = new Date(0);
    const instant = date.toISOString();
    Object.assign(date, { toJSON: () => undefined, toISOString: () => "changed", getTime: () => NaN });
    expect(stringifyJSON(date)).toBe(JSON.stringify(instant));
    expect(canonicalJSON(date)).toBe(JSON.stringify(instant));
    expect(captureJSONInput(date)).toBe(instant);
    expect(equalJSON(date, instant)).toBe(true);
    expect(captureJSONInput(new Date(NaN))).toBeNull();
  });

  it("reads own array slots within the original length", () => {
    const items = Array(2);
    Object.setPrototypeOf(items, Object.create(Array.prototype, { 1: { value: "inherited" } }));
    Object.defineProperty(items, 0, {
      get() {
        items.push("late");
        return "first";
      },
    });
    expect(stringifyJSON(items)).toBe('["first",null]');
  });

  it("compares the admitted JSON representation symmetrically", () => {
    const date = new Date("2026-01-02T03:04:05Z");
    for (const [left, right, equal] of [
      [Array(1), [null], true],
      [Array(1), [1], false],
      [{ present: 1, omitted: undefined }, { present: 1n }, true],
      [date, date.toISOString(), true],
      [date, {}, false],
      [new Date(NaN), null, true],
      [[undefined], [null], true],
    ] as const) {
      expect(equalJSON(left, right)).toBe(equal);
      expect(equalJSON(right, left)).toBe(equal);
    }
  });

  it("captures getters once and freezes only the detached JSON representation", () => {
    let reads = 0;
    const date = new Date("2026-01-02T03:04:05Z");
    const list: unknown[] = Array(3);
    list[2] = 2n;
    const source = {
      get value() {
        reads++;
        return { small: 1n, date, list, omitted: undefined };
      },
    };
    const captured = freezeJSON(source);
    expect(reads).toBe(1);
    expect(captured).toEqual({ value: { small: 1, date: date.toISOString(), list: [null, null, 2] } });
    expect(Object.isFrozen(captured)).toBe(true);
    expect(Object.isFrozen(source)).toBe(false);
    expect(Object.isFrozen(date)).toBe(false);
    expect(() => {
      Object.assign((captured as { value: unknown }).value!, { small: 4 });
    }).toThrow(TypeError);
  });

  it("preserves input presence until the wire snapshot normalizes it", () => {
    const items = Array(3);
    items[1] = undefined;
    items[2] = new ExactNumber("1");
    const source = { ["__proto__"]: items, omitted: undefined, native: -0, exact: new ExactNumber("-0") };
    const input = captureJSONInput(source) as typeof source;
    expect(Object.hasOwn(input, "omitted")).toBe(true);
    expect(Object.hasOwn(input.__proto__, 0)).toBe(false);
    expect(Object.hasOwn(input.__proto__, 1)).toBe(true);
    expect(input.__proto__[2]).toBeInstanceOf(ExactNumber);
    const expected = parseJSON(stringifyJSON(source));
    for (const copy of [cloneJSON(input), freezeJSON(input)]) {
      expect(Object.getPrototypeOf(copy)).toBe(Object.prototype);
      expect(isJSONObject(copy) && Object.hasOwn(copy, "__proto__")).toBe(true);
      expect(copy).toStrictEqual(expected);
    }
  });

  it("rejects the same invalid members when cloning and writing JSON", () => {
    const cycle: unknown[] = [];
    cycle.push(cycle);
    for (const value of [cycle, { bad: NaN }, [9007199254740992], { ["\ud800"]: true }, ["\udc00"], new Map()]) {
      for (const encode of [cloneJSON, freezeJSON, stringifyJSON]) {
        expect(() => encode(value)).toThrow();
      }
    }
  });

  it("does not claim that arbitrary caller types survive serialization", () => {
    const date = new Date("2026-01-02T03:04:05Z");
    expectTypeOf(cloneJSON(date)).toEqualTypeOf<JSONValue | undefined>();
    expectTypeOf(freezeJSON(1n)).toEqualTypeOf<FrozenJSONValue | undefined>();
    expect(cloneJSON(date)).toBe(date.toISOString());
    expect(cloneJSON(1n)).toBe(1);
    expect(cloneJSON(undefined)).toBeUndefined();
    expect(freezeJSON(undefined)).toBeUndefined();
    const toJSON = () => "not an admitted conversion";
    expect(() => cloneJSON({ toJSON })).toThrow(/function is not a JSON value/);
    expect(() => equalJSON({ toJSON }, "not an admitted conversion")).toThrow(/function is not a JSON value/);
  });
});

describe("recorded JSON presentation", () => {
  it("indents exact values without quoting or rounding their numeric literals", () => {
    const source = '{"id":9007199254740993,"data":[0.1000000000000000000001,1e999999999,-0],"中文":"保留两处  空格"}';
    const value = parseJSON(source);
    const text = prettyJSON(value);
    expect(text).toBe(
      [
        "{",
        '  "id": 9007199254740993,',
        '  "data": [',
        "    0.1000000000000000000001,",
        "    1e999999999,",
        "    -0",
        "  ],",
        '  "中文": "保留两处  空格"',
        "}",
      ].join("\n"),
    );
    expect(stringifyJSON(parseJSON(text))).toBe(source);
    expect(stringifyJSON(value)).toBe(source);
  });

  it("changes only source whitespace, retaining repeated members and string escapes", () => {
    const source = '{"n":1.0,"n":1e+99,"text":"a  b\\u4e2d\\n"}';
    expect(formatJSONText(source)).toBe('{\n  "n": 1.0,\n  "n": 1e+99,\n  "text": "a  b\\u4e2d\\n"\n}');
  });

  it("retains the serializer's refusal of unsafe and unsupported values", () => {
    for (const value of [undefined, NaN, 9007199254740992, new Map()]) {
      expect(() => prettyJSON(value)).toThrow(TypeError);
    }
  });
});

describe("exact numeric semantics", () => {
  it("keeps the significant digits between long zero runs", () => {
    const decimal = new ExactNumber("0." + "0".repeat(1000) + "1000");
    expect(equalJSON(decimal, new ExactNumber("1e-1001"))).toBe(true);
  });

  it.each([
    ["1e-9007199254740992", "0", 1],
    ["-1e-9007199254740992", "0", -1],
    ["1e9007199254740992", "9e9007199254740991", 1],
    ["123e-2", "1.2300", 0],
    ["-123e-2", "-1.24", 1],
    ["0e999999999999999999999999", "-0", 0],
    ["100e999999999999999999999999", "1e1000000000000000000000001", 0],
  ] as const)("compares %s and %s without rounding", (left, right, expected) => {
    const a = new ExactNumber(left);
    const b = new ExactNumber(right);
    expect(compareJSONNumbers(a, b)).toBe(expected);
    expect(compareJSONNumbers(b, a)).toBe(expected === 0 ? 0 : -expected);
    expect(equalJSON(a, b)).toBe(expected === 0);
  });

  it.each([
    ["1e-9007199254740992", false],
    ["1e9007199254740992", true],
    ["0e-999999999999999999999999", true],
    ["12.00", true],
    ["120e-1", true],
    ["120e-2", false],
    ["-0.001", false],
  ] as const)("classifies integer %s exactly", (literal, expected) => {
    expect(isJSONInteger(new ExactNumber(literal))).toBe(expected);
  });
});

describe("number projection", () => {
  it("rejects invalid input at the projection boundary", () => {
    const cycle: unknown[] = [];
    cycle.push(cycle);
    const sparse: unknown[] = [];
    sparse.length = 1;
    const invalid: unknown[] = [undefined, NaN, new Map(), sparse, { nested: undefined }, cycle];
    for (const value of invalid) {
      expect(() => projectNumbers(value)).toThrow(TypeError);
    }
    const shared: unknown = { amount: 3n };
    expect(projectNumbers([shared, shared])).toEqual([{ amount: 3 }, { amount: 3 }]);
  });
  it("projects every exactly representable number in a document", () => {
    const projected = projectNumbers(parseJSON('{"a":[1.0,2e1,{"b":9007199254740991}],"c":"1","d":null}'));
    expect(projected).toEqual({ a: [1, 20, { b: 9007199254740991 }], c: "1", d: null });
    expectTypeOf(projected).toEqualTypeOf<ProjectedJSONValue>();
  });
  it.each(["9007199254740993", "0.1000000000000000000001", "1e999"])("refuses %s instead of rounding it", (number) => {
    expect(() => projectNumbers(parseJSON(`{"a":[${number}]}`))).toThrow(RangeError);
  });
});
