import { PROFILE } from "./profile.generated.js";
import { exceeded, PORTABLE_LIMITS } from "./limits.js";

const SYNTAX = PROFILE.pattern;

export function compilePattern(source: string): RegExp {
  if (Buffer.byteLength(source) > PORTABLE_LIMITS.maxPatternBytes) {
    exceeded("the bytes of a pattern", PORTABLE_LIMITS.maxPatternBytes);
  }
  const translator = new PatternTranslator(source);
  while (!translator.done) {
    translator.next();
  }
  return translator.finish();
}

class PatternTranslator {
  readonly #source: string;
  #index = 0;
  #expression = "";
  #inClass = false;
  #classAtoms = 0;

  constructor(source: string) {
    this.#source = source;
  }

  get done(): boolean {
    return this.#index >= this.#source.length;
  }

  next(): void {
    const char = this.#source[this.#index++]!;
    if (char === "\\") {
      this.#escape();
    } else if (char === "[") {
      this.#openClass();
    } else if (char === "]") {
      this.#closeClass();
    } else if (this.#inClass) {
      this.#classCharacter(char);
    } else if (SYNTAX.variableWidth.includes(char)) {
      throw new Error(`the pattern uses ${char}, but each of its parts must have a fixed length`);
    } else if (char === "{") {
      this.#repetition();
    } else {
      this.#expression += char === "." ? SYNTAX.dot : char;
    }
  }

  finish(): RegExp {
    if (this.#inClass) throw new Error("a [ in the pattern has no ]");
    return new RegExp(this.#expression, "u");
  }

  #escape(): void {
    const position = this.#index;
    const name = this.#source[this.#index++];
    if (name === undefined) throw new Error("the pattern ends with an incomplete escape");
    const escape = SYNTAX.escapes.find((candidate) => candidate.name === name);
    if (escape) {
      this.#publishedEscape(escape, position);
    } else if (name === "x") {
      this.#hexEscape();
    } else if (SYNTAX.literalEscapes.includes(name) || (this.#inClass && name === "-")) {
      this.#expression += "\\" + name;
    } else {
      throw this.#unsupported(name);
    }
    if (this.#inClass) this.#classAtoms++;
  }

  #publishedEscape(escape: (typeof SYNTAX.escapes)[number], position: number): void {
    if (this.#inClass && escape.atom === "set" && this.#rangeEndpoint(position)) {
      throw new Error(`\\${escape.name} cannot be the end of a range in the pattern`);
    }
    if (this.#inClass && escape.atom === "assertion") throw this.#unsupported(escape.name);
    this.#expression += this.#inClass ? escape.expression.slice(1, -1) : escape.expression;
  }

  #unsupported(name: string): Error {
    return new Error(`\\${name} is not supported here in the pattern`);
  }

  #rangeEndpoint(position: number): boolean {
    return this.#source[position - 2] === "-" || this.#source[position + 1] === "-";
  }

  #hexEscape(): void {
    const hex = this.#source.slice(this.#index, this.#index + SYNTAX.hexWidth);
    if (hex.length !== SYNTAX.hexWidth || !/^[0-9a-fA-F]+$/.test(hex)) {
      throw new Error(`\\x in the pattern needs ${SYNTAX.hexWidth} hexadecimal digits`);
    }
    this.#expression += "\\x" + hex;
    this.#index += SYNTAX.hexWidth;
  }

  #openClass(): void {
    if (this.#inClass) throw new Error("the pattern has a [ between [ and ]; write \\[ instead");
    this.#inClass = true;
    this.#classAtoms = 0;
    this.#expression += "[";
  }

  #closeClass(): void {
    if (!this.#inClass) throw new Error("a ] in the pattern has no [");
    if (this.#classAtoms === 0) throw new Error("the pattern has nothing between [ and ]");
    this.#inClass = false;
    this.#expression += "]";
  }

  #classCharacter(char: string): void {
    const negation = char === "^" && this.#source[this.#index - 2] === "[";
    if (!negation) this.#classAtoms++;
    this.#expression += char;
  }

  #repetition(): void {
    const end = this.#source.indexOf("}", this.#index);
    const count = this.#source.slice(this.#index, end);
    if (end < 0 || !/^(?:0|[1-9][0-9]*)$/.test(count) || Number(count) > PORTABLE_LIMITS.maxPatternRepeat) {
      throw new Error(`a repetition in the pattern must be {n} with n up to ${PORTABLE_LIMITS.maxPatternRepeat}`);
    }
    this.#expression += this.#source.slice(this.#index - 1, end + 1);
    this.#index = end + 1;
  }
}
