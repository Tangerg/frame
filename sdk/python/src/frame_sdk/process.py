"""Author a managed local-process plugin over the current Frame wire."""

import asyncio
from collections.abc import Awaitable, Callable, Mapping
from contextlib import contextmanager
from dataclasses import dataclass
from enum import Enum, auto
import inspect
import re
import sys
from types import MappingProxyType
import uuid

from ._peer import Peer, _Refusal, _stop_cancellation_observer, _unknown
from ._profile import WIRE, WIRE_PROFILE, exact_fields, wire_shape
from ._stream import StreamCall, StreamFailure, forward_cancellation
from .contract import Capability, _ABSENT, valid_digest, valid_name
from .json import JSONNumber, capture_json
from .lifetime import CallContext, Lifetime


@dataclass(frozen=True)
class Unit:
    id: str
    imports: Mapping[str, Capability]
    exports: Mapping[str, Capability]
    prepare: Callable[["Setup"], "Prepared | Awaitable[Prepared]"]

    def __post_init__(self):
        if not valid_name(self.id) or not callable(self.prepare):
            raise ValueError("unit requires an identity and prepare callback")
        for field in ("imports", "exports"):
            values = getattr(self, field)
            if not isinstance(values, Mapping):
                raise ValueError("unit capabilities must be published before serving")
            captured = dict(values)
            if any(not valid_name(name) or type(capability) is not Capability for name, capability in captured.items()):
                raise ValueError("unit capabilities must be published before serving")
            object.__setattr__(self, field, MappingProxyType(captured))


@dataclass(frozen=True)
class Prepared:
    exports: dict[str, dict[str, Callable]]
    activate: Callable[[CallContext], Awaitable[None] | None] | None = None


@dataclass(frozen=True)
class Imported:
    _source: dict
    service: "Remote"

    @property
    def source(self) -> dict:
        return capture_json(self._source)


@dataclass(frozen=True)
class Setup:
    lifetime: Lifetime
    imports: Mapping[str, tuple[Imported, ...]]


class _Phase(Enum):
    NEW = auto()
    DESCRIBED = auto()
    PREPARING = auto()
    PREPARED = auto()
    ACTIVATING = auto()
    ACTIVE = auto()


async def _call(function, *args):
    value = function(*args)
    return await value if inspect.isawaitable(value) else value


class Remote:
    def __init__(self, instance: "_Instance", handle: str, capability: Capability):
        self._instance, self._handle, self._capability = instance, handle, capability

    async def invoke(self, member: str, value: object, *, command_id: object = _ABSENT,
                     context: CallContext | None = None,
                     on_chunk: Callable[[object, CallContext], Awaitable[None] | None] | None = None) -> object:
        instance = self._instance
        instance.expect(_Phase.ACTIVATING, _Phase.ACTIVE)
        method = self._capability.method(member)
        admitted = method.admit_input(value, command_id)
        if (method.streaming and not callable(on_chunk)) or (not method.streaming and on_chunk is not None):
            raise ValueError("stream consumer differs from the declared method")
        cancelled = asyncio.Event()
        if context is not None:
            context.check_cancelled()
        params = {"handle": self._handle, "member": member, "input": admitted}
        if command_id is not _ABSENT:
            params["commandID"] = command_id

        async def request():
            result = await instance.peer.request(WIRE["methods"]["call"], params, cancelled)
            try:
                return method.admit_output(result)
            except (ValueError, TypeError) as error:
                raise _unknown() from error

        with instance.life._admit(cancelled):
            forward = asyncio.create_task(forward_cancellation(context._cancellation, cancelled)) if context is not None else None
            try:
                if on_chunk is None:
                    return await request()
                stream = StreamCall(cancelled)
                token = params["stream"] = uuid.uuid4().hex

                async def receive(chunk, wait):
                    async def consume():
                        await _call(on_chunk, method.admit_chunk(chunk), CallContext(cancelled))
                    await stream.deliver(consume, wait)

                instance._streams[token] = receive
                try:
                    async with stream.run():
                        return await request()
                finally:
                    del instance._streams[token]
            finally:
                if forward is not None:
                    await _stop_cancellation_observer(forward)


class _Instance:
    def __init__(self, unit: Unit):
        self.unit, self.life, self.phase = unit, Lifetime(), _Phase.NEW
        self.peer: Peer
        self._exports = {}
        self._streams: dict[str, Callable[[object, asyncio.Event], Awaitable[None]]] = {}
        self._activate = None

    def expect(self, *phases: _Phase):
        if self.life.closing or self.phase not in phases:
            raise _Refusal(WIRE["errors"]["closed"], "operation outside its admitted phase")

    def transition(self, before: _Phase, after: _Phase, cancelled: asyncio.Event):
        if cancelled.is_set():
            raise asyncio.CancelledError
        self.expect(before)
        self.phase = after

    @contextmanager
    def author_work(self, cancelled: asyncio.Event):
        with self.life._admit(cancelled):
            try:
                yield
            except StreamFailure:
                raise
            except Exception as error:
                if cancelled.is_set():
                    raise asyncio.CancelledError from error
                raise _unknown() from error

    @contextmanager
    def advancing(self, before: _Phase, running: _Phase, complete: _Phase, cancelled: asyncio.Event):
        self.transition(before, running, cancelled)
        try:
            with self.author_work(cancelled):
                yield
            self.transition(running, complete, cancelled)
        finally:
            if self.phase is running:
                self.life.begin_close()

    async def dispatch(self, method: str, params: dict, cancelled: asyncio.Event):
        methods = WIRE["methods"]
        if method == methods["hello"]:
            return self.hello(params, cancelled)
        if method == methods["prepare"]:
            return await self.prepare(params, cancelled)
        if method == methods["activate"]:
            return await self.activate(params, cancelled)
        if method == methods["call"]:
            return await self.call(params, cancelled)
        if method == methods["close"]:
            _shape(params, None)
            try:
                await self.life.close()
            except BaseExceptionGroup as error:
                # Cleanup cancellation is retained in Lifetime's failure group.
                raise _unknown() from error
            return True
        if method == methods["chunk"]:
            return await self.chunk(params, cancelled)
        raise _Refusal(WIRE["errors"]["invalid"], "unknown operation")

    def hello(self, params: dict, cancelled: asyncio.Event):
        _shape(params, "hello")
        maximum = params["maxFrameBytes"]
        if (params["protocol"] != WIRE_PROFILE["protocol"] or type(maximum) is not JSONNumber
                or re.fullmatch(r"[1-9][0-9]*", maximum.lexeme) is None or maximum.fraction > sys.maxsize):
            raise _Refusal(WIRE["errors"]["contract"], "protocol mismatch")
        self.transition(_Phase.NEW, _Phase.DESCRIBED, cancelled)
        self.peer.max_frame = min(int(maximum), self.peer.max_frame)
        return {"protocol": WIRE_PROFILE["protocol"], "maxFrameBytes": self.peer.max_frame,
                "unit": self.unit.id,
                "imports": {name: capability.identity for name, capability in self.unit.imports.items()},
                "exports": {name: capability.identity for name, capability in self.unit.exports.items()}}

    async def prepare(self, params: dict, cancelled: asyncio.Event):
        _shape(params, "preparation")
        try:
            exact_fields(params["imports"], self.unit.imports)
            imports = {}
            for slot, capability in self.unit.imports.items():
                bindings = params["imports"][slot]
                if type(bindings) is not list:
                    raise ValueError("approved bindings must be arrays")
                values = []
                for grant in bindings:
                    _grant(grant, capability)
                    values.append(Imported(capture_json(grant["source"]), Remote(self, grant["handle"], capability)))
                imports[slot] = tuple(values)
        except (ValueError, TypeError) as error:
            raise _Refusal(WIRE["errors"]["contract"], "approved imports differ from declaration") from error
        with self.advancing(_Phase.DESCRIBED, _Phase.PREPARING, _Phase.PREPARED, cancelled):
            prepared = await _call(self.unit.prepare, Setup(self.life, MappingProxyType(imports)))
            if type(prepared) is not Prepared:
                raise ValueError("prepare must return Prepared")
            exact_fields(prepared.exports, self.unit.exports)
            if prepared.activate is not None and not callable(prepared.activate):
                raise ValueError("activation must be callable")
            self._exports = {name: capability._bind(prepared.exports[name])
                             for name, capability in self.unit.exports.items()}
            self._activate = prepared.activate
        return True

    async def activate(self, params: dict, cancelled: asyncio.Event):
        _shape(params, None)
        with self.advancing(_Phase.PREPARED, _Phase.ACTIVATING, _Phase.ACTIVE, cancelled):
            activate, self._activate = self._activate, None
            if activate is not None:
                await _call(activate, CallContext(cancelled))
        return True

    async def call(self, params: dict, cancelled: asyncio.Event):
        self.expect(_Phase.ACTIVE)
        _shape(params, "call")
        try:
            handle, member = params["handle"], params["member"]
            if not valid_name(handle) or not valid_name(member) or handle not in self._exports:
                raise ValueError("unknown export handle")
            method = self.unit.exports[handle].method(member)
            token = params.get("stream", _ABSENT)
            if (method.streaming and not valid_name(token)) or (not method.streaming and token is not _ABSENT):
                raise ValueError("stream token differs from the declared method")
            command_id = params.get("commandID", _ABSENT)
            value = method.admit_input(params["input"], command_id)
        except (ValueError, TypeError) as error:
            raise _Refusal(WIRE["errors"]["contract"], "service contract mismatch") from error
        identity = None if command_id is _ABSENT else command_id
        handler = self._exports[handle][member]
        with self.author_work(cancelled):
            if not method.streaming:
                return method.admit_output(await _call(handler, value, CallContext(cancelled, identity)))
            stream = StreamCall(cancelled)

            async def emit(chunk):
                async def send():
                    admitted = method.admit_chunk(chunk)
                    ack = await self.peer.request(WIRE["methods"]["chunk"], {"stream": token, "value": admitted}, cancelled)
                    if ack is not True:
                        raise ValueError("chunk was not acknowledged")
                await stream.deliver(send)

            async with stream.run():
                return method.admit_output(await _call(handler, value, CallContext(cancelled, identity, emit)))

    async def chunk(self, params: dict, cancelled: asyncio.Event):
        _shape(params, "chunk")
        token = params["stream"]
        receiver = self._streams.get(token) if valid_name(token) else None
        if receiver is None:
            raise _Refusal(WIRE["errors"]["contract"], "stream is not open")
        await receiver(params["value"], cancelled)
        return True


def _shape(value: object, name: str | None):
    try:
        wire_shape(value, name) if name else exact_fields(value, ())
    except (TypeError, ValueError) as error:
        raise _Refusal(WIRE["errors"]["invalid"], "invalid payload") from error


def _contract(reference: object):
    wire_shape(reference, "contract")
    if not valid_name(reference["name"]) or not valid_name(reference["version"]) or not valid_digest(reference["digest"]):
        raise ValueError("invalid contract identity")
    if reference["mode"] != "portable" or reference["kind"] not in ("service", "point"):
        raise ValueError("unsupported portable contract")


def _grant(grant: object, capability: Capability):
    wire_shape(grant, "grant")
    source = grant["source"]
    wire_shape(source, "source")
    if not valid_name(grant["handle"]) or not valid_digest(source["release"]) or any(not valid_name(source[k]) for k in ("installationId", "unitId", "export")):
        raise ValueError("invalid approved source")
    reference = source["contract"]
    _contract(reference)
    if reference["kind"] == "point":
        if "valueContract" not in grant:
            raise ValueError("point grant requires its value service")
        reference = grant["valueContract"]
        _contract(reference)
    elif "valueContract" in grant:
        raise ValueError("service grant cannot replace its contract")
    if reference["kind"] != "service" or reference["name"] != capability.reference or reference["digest"] != capability.identity:
        raise ValueError("approved capability mismatch")


async def serve(unit: Unit, reader, writer) -> None:
    """Join the duplex conversation, accepted handlers, background work and cleanup."""
    if type(unit) is not Unit:
        writer.close()
        await writer.wait_closed()
        raise TypeError("serve requires an admitted Unit")
    instance = _Instance(unit)
    peer = instance.peer = Peer(reader, writer, instance.dispatch)
    peer.start()
    cancelled = False
    try:
        await peer.done.wait()
    except asyncio.CancelledError:
        cancelled = True
    finally:
        instance.life.begin_close()
        peer.end()
        retirement = asyncio.create_task(_retire(peer, instance.life))
        # Serve owns this cleanup. Repeated cancellation may stop a caller's
        # interest, but must not cancel or detach the original handler's exit.
        while not retirement.done():
            try:
                await asyncio.shield(retirement)
            except asyncio.CancelledError:
                cancelled = True
        retirement.result()
    if cancelled:
        raise asyncio.CancelledError
    if peer.cause is not None:
        raise peer.cause


async def _retire(peer: Peer, lifetime: Lifetime) -> None:
    await peer.join()
    await lifetime.close()


class _WritePipe(asyncio.Protocol):
    def __init__(self):
        self.ready = asyncio.Event()
        self.ready.set()
        self.closed = asyncio.get_running_loop().create_future()
        self.error = None

    def connection_made(self, transport):
        self.transport = transport

    def pause_writing(self):
        self.ready.clear()

    def resume_writing(self):
        self.ready.set()

    def connection_lost(self, error):
        self.error = error
        self.ready.set()
        if not self.closed.done():
            self.closed.set_result(None)

    def write(self, data: bytes):
        self.transport.write(data)

    async def drain(self):
        await self.ready.wait()
        if self.error:
            raise self.error
        if self.closed.done():
            raise ConnectionError("stdio output closed")

    def close(self):
        self.transport.close()

    async def wait_closed(self):
        await self.closed


async def serve_stdio(unit: Unit) -> None:
    """Serve binary stdin/stdout pipes. Application diagnostics belong on stderr."""
    if type(unit) is not Unit:
        raise TypeError("serve_stdio requires an admitted Unit")
    loop = asyncio.get_running_loop()
    reader = asyncio.StreamReader(limit=WIRE["maxFrameBytes"])
    transport, _ = await loop.connect_read_pipe(lambda: asyncio.StreamReaderProtocol(reader), sys.stdin.buffer)
    writer = _WritePipe()
    try:
        await loop.connect_write_pipe(lambda: writer, sys.stdout.buffer)
        await serve(unit, reader, writer)
    finally:
        transport.close()
