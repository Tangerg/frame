"""Portable Frame contracts and unary local-process plugin authoring."""

from ._version import __version__
from ._peer import ProcessError
from .contract import Capability, Method, MethodKind
from .json import JSONNumber, capture_json, digest_json, equal_json, parse_json, stringify_json
from .lifetime import CallContext, Lifetime
from .process import Imported, Prepared, Remote, Setup, Unit, serve, serve_stdio
from .schema import Schema, SchemaMismatch

__all__ = ["__version__", "Capability", "Method", "MethodKind", "JSONNumber", "capture_json",
           "digest_json", "equal_json", "parse_json", "stringify_json", "CallContext", "Lifetime",
           "Imported", "Prepared", "ProcessError", "Remote", "Setup", "Unit", "serve", "serve_stdio",
           "Schema", "SchemaMismatch"]
