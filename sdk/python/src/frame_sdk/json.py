"""Exact JSON values. Numeric spelling is retained in contract identity."""

from dataclasses import dataclass
from decimal import Decimal
from fractions import Fraction
from functools import cached_property
import hashlib
import json as _json
import re

from ._profile import LIMITS

_NUMBER = re.compile(r"-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?(?:[eE]([+-]?[0-9]+))?")
# A string runs to its closing quote or, when malformed, to the end of the text.
_STRING = re.compile(r'"[^"\\]*(?:\\.[^"\\]*)*(?:"|\\?\Z)', re.DOTALL)
_NON_BRACKETS = re.compile(r"[^\[\]{}]+")


@dataclass(frozen=True)
class JSONNumber:
    lexeme: str

    def __post_init__(self) -> None:
        if type(self.lexeme) is not str or len(self.lexeme) > LIMITS["maxNumberBytes"]:
            raise ValueError("number literal exceeds profile limit")
        number = _NUMBER.fullmatch(self.lexeme)
        if number is None:
            raise ValueError("invalid JSON number")
        if number[1] is not None and abs(int(number[1])) > LIMITS["maxAbsExponent"]:
            raise ValueError("absolute number exponent exceeds profile limit")

    @cached_property
    def fraction(self) -> Fraction:
        return Fraction(Decimal(self.lexeme))

    def __int__(self) -> int:
        if self.fraction.denominator != 1:
            raise ValueError("JSON number is not an integer")
        return self.fraction.numerator

    def __str__(self) -> str:
        return self.lexeme


def _string(value: str) -> str:
    value.encode("utf-8", "strict")
    return _json.dumps(value, ensure_ascii=False)


@dataclass
class JSONSize:
    nodes: int = 0
    keys: int = 0
    depth: int = 0
    weight: int = 0
    equality: int = 0


def _walk(value: object, *, descriptor: bool, detach: bool) -> tuple[object, JSONSize]:
    size = JSONSize()
    path: set[int] = set()
    maximum = LIMITS["maxDescriptorNodes" if descriptor else "maxValueNodes"]

    def visit(item: object, depth: int) -> object:
        size.nodes += 1
        size.depth = max(size.depth, depth)
        if depth > LIMITS["maxJSONDepth"] or size.nodes > maximum:
            raise ValueError("JSON value exceeds profile limit")
        size.weight += 1
        if type(item) in (dict, list):
            if id(item) in path:
                raise ValueError("cyclic Python value is not JSON")
            path.add(id(item))
            start = size.weight
            if type(item) is dict:
                result = {} if detach else None
                for key, child in item.items():
                    if type(key) is not str:
                        raise TypeError("JSON object keys must be strings")
                    size.keys += 1
                    size.weight += max(1, len(key.encode("utf-8", "strict")))
                    child = visit(child, depth + 1)
                    if result is not None:
                        result[key] = child
            else:
                result = [] if detach else None
                for child in item:
                    child = visit(child, depth + 1)
                    if result is not None:
                        result.append(child)
                size.equality += max(0, len(item) - 1) * (size.weight - start)
            path.remove(id(item))
            return result
        elif type(item) is str:
            size.weight += len(item.encode("utf-8", "strict"))
        elif type(item) is JSONNumber:
            size.weight += len(item.lexeme)
            if detach:
                return JSONNumber(item.lexeme)
        elif type(item) is int:
            item = JSONNumber(str(item))
            size.weight += len(item.lexeme)
        elif item is not None and type(item) is not bool:
            raise TypeError("use JSONNumber for noninteger numbers; arbitrary Python objects are not JSON")
        return item

    return visit(value, 1), size


def measure(value: object, *, descriptor: bool = False) -> JSONSize:
    return _walk(value, descriptor=descriptor, detach=False)[1]


def stringify_json(value: object, *, canonical: bool = False, descriptor: bool = False) -> str:
    measure(value, descriptor=descriptor)
    return _encode_json(value, canonical=canonical, descriptor=descriptor)


def _encode_json(value: object, *, canonical: bool, descriptor: bool) -> str:
    def encode(item: object) -> str:
        if item is None:
            return "null"
        if type(item) is bool:
            return "true" if item else "false"
        if type(item) is JSONNumber:
            return item.lexeme
        if type(item) is int:
            return str(item)
        if type(item) is str:
            return _string(item)
        if type(item) is list:
            return "[" + ",".join(map(encode, item)) + "]"
        keys = sorted(item, key=lambda key: key.encode("utf-16-be")) if canonical else item
        return "{" + ",".join(_string(key) + ":" + encode(item[key]) for key in keys) + "}"

    text = encode(value)
    if descriptor and len(text.encode("utf-8")) > LIMITS["maxDescriptorBytes"]:
        raise ValueError("descriptor bytes exceed profile limit")
    return text


def parse_json(text: str | bytes, *, descriptor: bool = False) -> object:
    if type(text) is bytes:
        text = text.decode("utf-8", "strict")
    if type(text) is not str:
        raise TypeError("JSON text must be str or bytes")
    raw = text.encode("utf-8", "strict")
    if descriptor and len(raw) > LIMITS["maxDescriptorBytes"]:
        raise ValueError("descriptor bytes exceed profile limit")
    # Refuse deep trees before the stdlib decoder allocates or recurses into
    # them. The regex engine drops strings and scalars, so Python visits only
    # the brackets instead of every character.
    depth = 0
    for char in _NON_BRACKETS.sub("", _STRING.sub("", text)):
        if char in "[{":
            depth += 1
            if depth > LIMITS["maxJSONDepth"]:
                raise ValueError("JSON depth exceeds profile limit")
        else:
            depth -= 1

    def object_pairs(pairs):
        result = {}
        for key, value in pairs:
            if key in result:
                raise ValueError("duplicate JSON member")
            result[key] = value
        return result

    def invalid_constant(_):
        raise ValueError("nonfinite JSON number")

    result = _json.loads(text, object_pairs_hook=object_pairs, parse_int=JSONNumber,
                         parse_float=JSONNumber, parse_constant=invalid_constant)
    measure(result, descriptor=descriptor)
    return result


def capture_value(value: object, *, descriptor: bool = False) -> tuple[object, JSONSize]:
    captured, size = _walk(value, descriptor=descriptor, detach=True)
    if descriptor:
        _encode_json(captured, canonical=False, descriptor=True)
    return captured, size


def capture_json(value: object, *, descriptor: bool = False) -> object:
    return capture_value(value, descriptor=descriptor)[0]


def digest_json(value: object) -> str:
    return hashlib.sha256(stringify_json(value, canonical=True).encode("utf-8")).hexdigest()


def equal_json(left: object, right: object) -> bool:
    return _equality_key(left) == _equality_key(right)


def _equality_key(value: object) -> tuple[type, object]:
    # The type tag keeps booleans distinct from numbers. Fractions and
    # integers already share exact equality and hashing in Python.
    kind = type(value)
    if kind is int:
        return JSONNumber, value
    if kind is JSONNumber:
        return JSONNumber, value.fraction
    if kind is dict:
        return dict, frozenset((name, _equality_key(child)) for name, child in value.items())
    if kind is list:
        return list, tuple(map(_equality_key, value))
    return kind, value
