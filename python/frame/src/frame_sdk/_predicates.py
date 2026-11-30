"""Portable pattern and format predicates projected from the Go profile."""

import re

from ._profile import CONTRACT, LIMITS


def compile_pattern(source: str) -> re.Pattern:
    if len(source.encode("utf-8")) > LIMITS["maxPatternBytes"]:
        raise ValueError("pattern bytes exceed profile limit")
    syntax = CONTRACT["pattern"]
    escapes = {entry["name"]: entry for entry in syntax["escapes"]}
    expression, index, in_class, atoms, repeatable = [], 0, False, 0, False
    while index < len(source):
        char = source[index]
        index += 1
        if char == "\\":
            position = index
            if index == len(source):
                raise ValueError("incomplete pattern escape")
            name = source[index]
            index += 1
            atom = escapes.get(name)
            if atom:
                if in_class and (not atom["class"] or atom["set"] and (
                    position > 1 and source[position - 2] == "-" or
                    position + 1 < len(source) and source[position + 1] == "-"
                )):
                    raise ValueError("invalid class escape")
                if name == "B":
                    # Python before 3.14 excludes empty input from \B; Go does not.
                    translated = r"(?!\b)"
                else:
                    translated = re.sub(r"\\u\{([0-9a-f]+)\}",
                                        lambda m: "\\U" + format(int(m[1], 16), "08x"), atom["expression"])
                expression.append(translated[1:-1] if in_class else translated)
                repeatable = atom["class"]
            elif name == "x":
                width = syntax["hexWidth"]
                digits = source[index:index + width]
                if len(digits) != width or re.fullmatch("[0-9a-fA-F]+", digits) is None:
                    raise ValueError("invalid hexadecimal escape")
                expression.append("\\x" + digits)
                index += width
                repeatable = True
            elif name in syntax["literalEscapes"] or in_class and name == "-":
                expression.append("\\" + name)
                repeatable = True
            else:
                raise ValueError("unsupported pattern escape")
            if in_class:
                atoms += 1
        elif char == "[":
            if in_class:
                raise ValueError("nested pattern class")
            in_class, atoms = True, 0
            expression.append(char)
        elif char == "]":
            if not in_class or not atoms:
                raise ValueError("empty or unmatched pattern class")
            in_class, repeatable = False, True
            expression.append(char)
        elif in_class:
            if not (char == "^" and source[index - 2] == "["):
                atoms += 1
            expression.append(char)
        elif char in syntax["variableWidth"]:
            raise ValueError("pattern requires fixed-width atoms")
        elif char == "{":
            end = source.find("}", index)
            digits = source[index:end]
            if not repeatable or end < 0 or re.fullmatch(r"0|[1-9][0-9]*", digits) is None or int(digits) > LIMITS["maxPatternRepeat"]:
                raise ValueError("pattern requires a bounded fixed repetition")
            expression.append("{" + digits + "}")
            index, repeatable = end + 1, False
        else:
            expression.append({"^": r"\A", "$": r"\Z", ".": syntax["dot"]}.get(char, char))
            repeatable = char not in "^$"
    if in_class:
        raise ValueError("unmatched pattern class")
    return re.compile("".join(expression), re.ASCII)


def _date(text: str) -> bool:
    if re.fullmatch(r"[0-9]{4}-[0-9]{2}-[0-9]{2}", text) is None:
        return False
    year, month, day = map(int, text.split("-"))
    days = [31, 29 if year % 4 == 0 and (year % 100 != 0 or year % 400 == 0) else 28,
            31, 30, 31, 30, 31, 31, 30, 31, 30, 31]
    return 1 <= month <= 12 and 1 <= day <= days[month - 1]


def _time(text: str) -> bool:
    found = re.fullmatch(r"([0-9]{2}):([0-9]{2}):([0-9]{2})(?:\.[0-9]+)?(?:[Zz]|([+-])([0-9]{2}):([0-9]{2}))", text)
    if found is None:
        return False
    hour, minute, second = map(int, found.group(1, 2, 3))
    if hour >= 24 or minute >= 60 or second > 60:
        return False
    utc = hour * 60 + minute
    if found[4]:
        oh, om = int(found[5]), int(found[6])
        if oh >= 24 or om >= 60:
            return False
        utc += (1 if found[4] == "-" else -1) * (oh * 60 + om)
    return second < 60 or utc % 1440 == 1439


def _pointer(text: str) -> bool:
    return (not text or text.startswith("/")) and re.search(r"~(?:[^01]|$)", text) is None


def valid_format(name: str, text: str) -> bool:
    formats = CONTRACT["formats"]
    if name == formats["date"]:
        return _date(text)
    if name == formats["time"]:
        return _time(text)
    if name == formats["dateTime"]:
        return len(text) > 10 and text[10] in "Tt" and _date(text[:10]) and _time(text[11:])
    if name == formats["uuid"]:
        return re.fullmatch(r"[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}", text) is not None
    if name == formats["jsonPointer"]:
        return _pointer(text)
    if name == formats["relativeJSONPointer"]:
        prefix = re.match(r"(?:0|[1-9][0-9]*)(.*)\Z", text, re.DOTALL)
        return prefix is not None and (prefix[1] == "#" or _pointer(prefix[1]))
    raise ValueError("unsupported schema format")
