"""Captured portable contracts and explicit query/command invocation."""

from dataclasses import dataclass
from enum import StrEnum
import re
from types import MappingProxyType
import unicodedata

from ._profile import CONTRACT, IDENTITY, LIMITS, exact_fields
from .json import capture_json, digest_json
from .schema import Schema, SchemaMismatch


class MethodKind(StrEnum):
    QUERY = "query"
    COMMAND = "command"


def valid_name(value: object) -> bool:
    if type(value) is not str or not value:
        return False
    try:
        if len(value.encode("utf-8")) > IDENTITY["maxNameBytes"]:
            return False
    except UnicodeError:
        return False
    # Python's extra isspace C0 characters are controls and already forbidden.
    return not any(char.isspace() or unicodedata.category(char) == "Cc" for char in value)


def valid_digest(value: object) -> bool:
    return type(value) is str and re.fullmatch(IDENTITY["digestPattern"], value) is not None


_ABSENT = object()

def _method_identity(descriptor: dict) -> dict:
    return {**descriptor, "description": ""}


@dataclass(frozen=True, init=False)
class Method:
    name: str
    kind: MethodKind
    identity: str
    _input: Schema
    _output: Schema
    _chunk: Schema | None

    def __init__(self, descriptor: dict):
        self._compile(capture_json(descriptor, descriptor=True))

    @classmethod
    def _from_captured(cls, descriptor: dict):
        method = cls.__new__(cls)
        method._compile(descriptor)
        return method

    def _compile(self, descriptor: dict):
        shape = CONTRACT["descriptors"]["method"]
        exact_fields(descriptor, shape["required"], shape["optional"])
        if not valid_name(descriptor["name"]) or type(descriptor["description"]) is not str:
            raise ValueError("invalid method descriptor")
        if "target" in descriptor and not valid_name(descriptor["target"]):
            raise ValueError("invalid method target")
        kind = MethodKind(descriptor["kind"])
        if kind not in CONTRACT["descriptors"]["methodKinds"]:
            raise ValueError("unsupported method kind")
        input_schema, output_schema = Schema(descriptor["input"]), Schema(descriptor["output"])
        try:
            input_schema.admit(None)
        except SchemaMismatch:
            pass
        else:
            raise ValueError("method input must exclude null")
        object.__setattr__(self, "name", descriptor["name"])
        object.__setattr__(self, "kind", kind)
        object.__setattr__(self, "_input", input_schema)
        object.__setattr__(self, "_output", output_schema)
        object.__setattr__(self, "_chunk", Schema(descriptor["stream"]) if "stream" in descriptor else None)
        object.__setattr__(self, "identity", digest_json(_method_identity(descriptor)))

    def admit_input(self, value: object, command_id: object = _ABSENT) -> object:
        if self.kind == MethodKind.QUERY:
            if command_id is not _ABSENT:
                raise ValueError("query must not carry command identity")
        elif type(command_id) is not str or not command_id or len(command_id) > LIMITS["maxCommandIDCharacters"]:
            raise ValueError("bounded command identity required")
        else:
            command_id.encode("utf-8", "strict")
        return self._input.admit(value)

    def admit_output(self, value: object) -> object:
        return self._output.admit(value)

    @property
    def streaming(self) -> bool:
        return self._chunk is not None

    def admit_chunk(self, value: object) -> object:
        if self._chunk is None:
            raise ValueError("method is unary")
        return self._chunk.admit(value)


@dataclass(frozen=True, init=False)
class Capability:
    reference: str
    identity: str
    _descriptor: dict
    _methods: MappingProxyType

    def __init__(self, source: object):
        descriptor = capture_json(source, descriptor=True)
        shape = CONTRACT["descriptors"]["capability"]
        exact_fields(descriptor, shape["required"], shape["optional"])
        declared = descriptor["methods"]
        if descriptor["protocol"] != CONTRACT["protocol"] or not valid_name(descriptor["reference"]):
            raise ValueError("invalid portable capability")
        if type(declared) is not list or not 0 < len(declared) <= LIMITS["maxMethods"]:
            raise ValueError("invalid capability methods")
        methods = {}
        for item in declared:
            method = Method._from_captured(item)
            if method.name in methods:
                raise ValueError("duplicate method name")
            methods[method.name] = method
        descriptor["methods"].sort(key=lambda item: item["name"].encode("utf-8"))
        identity = digest_json({**descriptor, "methods": [_method_identity(method) for method in descriptor["methods"]]})
        object.__setattr__(self, "reference", descriptor["reference"])
        object.__setattr__(self, "identity", identity)
        object.__setattr__(self, "_descriptor", descriptor)
        object.__setattr__(self, "_methods", MappingProxyType(methods))

    @property
    def descriptor(self) -> dict:
        return capture_json(self._descriptor)

    def method(self, name: str) -> Method:
        try:
            return self._methods[name]
        except (KeyError, TypeError) as error:
            raise ValueError("capability member is not published") from error

    def _bind(self, handlers: dict) -> MappingProxyType:
        exact_fields(handlers, self._methods)
        if any(not callable(handler) for handler in handlers.values()):
            raise ValueError("method handler must be callable")
        return MappingProxyType(dict(handlers))
