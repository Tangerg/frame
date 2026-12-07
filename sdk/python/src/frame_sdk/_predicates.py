"""Portable pattern and format predicates projected from the Go profile."""

import calendar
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
            escape = escapes.get(name)
            if escape:
                if in_class and (escape["atom"] == "assertion" or escape["atom"] == "set" and (
                    position > 1 and source[position - 2] == "-" or
                    position + 1 < len(source) and source[position + 1] == "-"
                )):
                    raise ValueError("invalid class escape")
                if name == "B":
                    # Python before 3.14 excludes empty input from \B; Go does not.
                    translated = r"(?!\b)"
                else:
                    translated = re.sub(r"\\u\{([0-9a-f]+)\}",
                                        lambda m: "\\U" + format(int(m[1], 16), "08x"), escape["expression"])
                expression.append(translated[1:-1] if in_class else translated)
                repeatable = escape["atom"] != "assertion"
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


_HOURS_PER_DAY = 24
_MINUTES_PER_HOUR = 60
_SECONDS_PER_MINUTE = 60
_MINUTES_PER_DAY = _HOURS_PER_DAY * _MINUTES_PER_HOUR


def _date(text: str) -> bool:
    if re.fullmatch(r"[0-9]{4}-[0-9]{2}-[0-9]{2}", text) is None:
        return False
    year, month, day = map(int, text.split("-"))
    # datetime.date starts at year 1; RFC 3339 and Go also admit year 0000.
    if not 1 <= month <= 12:
        return False
    return 1 <= day <= calendar.mdays[month] + (month == 2 and calendar.isleap(year))


def _time(text: str) -> bool:
    found = re.fullmatch(r"([0-9]{2}):([0-9]{2}):([0-9]{2})(?:\.[0-9]+)?(?:[Zz]|([+-])([0-9]{2}):([0-9]{2}))", text)
    if found is None:
        return False
    hour, minute, second = map(int, found.group(1, 2, 3))
    if hour >= _HOURS_PER_DAY or minute >= _MINUTES_PER_HOUR or second > _SECONDS_PER_MINUTE:
        return False
    utc = hour * _MINUTES_PER_HOUR + minute
    if found[4]:
        offset_hour, offset_minute = int(found[5]), int(found[6])
        if offset_hour >= _HOURS_PER_DAY or offset_minute >= _MINUTES_PER_HOUR:
            return False
        utc += (1 if found[4] == "-" else -1) * (offset_hour * _MINUTES_PER_HOUR + offset_minute)
    # RFC 3339 permits a leap second only at the end of a UTC day.
    return second < _SECONDS_PER_MINUTE or utc % _MINUTES_PER_DAY == _MINUTES_PER_DAY - 1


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
