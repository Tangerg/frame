"""Bounded duplex process conversation; never an execution-exit owner."""

import asyncio
import re

from ._profile import WIRE, wire_shape
from .json import parse_json, stringify_json

_MAX_REQUEST_ID = (1 << 64) - 1
_READ_CHUNK_BYTES = 1 << 12
_REQUEST_ID_DIGITS = len(str(_MAX_REQUEST_ID))


class ProcessError(Exception):
    def __init__(self, code: str, message: str):
        if code not in WIRE["errors"].values():
            raise ValueError("unpublished process error code")
        super().__init__(message)
        self.code = code

    @property
    def outcome_unknown(self) -> bool:
        return self.code in (WIRE["errors"]["unknown"], WIRE["errors"]["cancelled"])


class _Refusal(ProcessError):
    """A framework refusal established before calling plugin code."""


def _unknown(cause: BaseException | None = None) -> ProcessError:
    failure = ProcessError(WIRE["errors"]["unknown"], "operation did not return a confirmed result")
    if cause is not None:
        failure.__cause__ = cause
    return failure


async def _stop_cancellation_observer(task: asyncio.Task) -> None:
    """Join only an Event.wait observer after the call's outcome is established."""
    task.cancel()
    while not task.done():
        try:
            await asyncio.shield(task)
        except asyncio.CancelledError:
            # A later observer cancellation cannot replace the original result
            # or turn an already dispatched operation into non-dispatch evidence.
            continue
    if not task.cancelled():
        task.result()


def _number(value: object) -> int:
    if type(value) is not str or len(value) > _REQUEST_ID_DIGITS or re.fullmatch(r"[1-9][0-9]*", value) is None:
        raise ValueError("invalid process request identity")
    number = int(value)
    if number > _MAX_REQUEST_ID:
        raise ValueError("process request identity overflow")
    return number


def _failure(identity: str, error: ProcessError) -> dict:
    return {"id": identity, "error": {"code": error.code, "message": error.args[0]}}


class Peer:
    def __init__(self, reader, writer, dispatch):
        self.reader, self.writer, self.dispatch = reader, writer, dispatch
        self._max_frame = WIRE["maxFrameBytes"]
        self._input_frame = bytearray()
        self._out = asyncio.Queue(2 * WIRE["maxInFlight"])
        self._pending: dict[str, asyncio.Future] = {}
        self._running: dict[str, tuple[asyncio.Event, asyncio.Task]] = {}
        self._next = self._last = 0
        self.done = asyncio.Event()
        self.cause: BaseException | None = None
        self._reader = self._writer = None

    def start(self) -> None:
        # Buffered EOF can retire both tasks on the reader's first turn.
        self._reader = asyncio.Task(self._read(), eager_start=False)
        self._writer = asyncio.Task(self._write(), eager_start=False)

    def reduce_frame(self, maximum: int) -> int:
        self._max_frame = min(maximum, self._max_frame)
        self._check_input_frame()
        return self._max_frame

    def _check_input_frame(self) -> None:
        if len(self._input_frame) + 1 > self._max_frame:
            # Hello can narrow the bound while the reader waits for more bytes.
            failure = ValueError("incoming frame exceeds limit")
            self.end(failure)
            raise failure

    def end(self, cause: BaseException | None = None) -> None:
        if self.done.is_set():
            return
        self.cause = cause
        self.done.set()
        for event, _task in self._running.values():
            event.set()
        for future in self._pending.values():
            future.set_result(_unknown(cause))
        self._pending.clear()
        self.writer.close()
        for task in (self._reader, self._writer):
            if task is not None and task is not asyncio.current_task():
                task.cancel()

    async def join(self) -> None:
        await asyncio.gather(self._reader, self._writer, return_exceptions=True)
        if self._running:
            await asyncio.gather(*(task for _, task in self._running.values()), return_exceptions=True)
        try:
            await self.writer.wait_closed()
        except (ConnectionError, OSError):
            pass

    def send(self, message: dict) -> None:
        data = stringify_json(message).encode("utf-8") + b"\n"
        if len(data) > self._max_frame:
            raise _Refusal(WIRE["errors"]["capacity"], "frame exceeds limit")
        if self.done.is_set():
            raise _Refusal(WIRE["errors"]["closed"], "channel is closed")
        try:
            self._out.put_nowait(data)
        except asyncio.QueueFull as error:
            raise _Refusal(WIRE["errors"]["capacity"], "output queue full") from error

    async def _write(self) -> None:
        try:
            while True:
                data = await self._out.get()
                self.writer.write(data)
                await self.writer.drain()
        except asyncio.CancelledError:
            pass
        except Exception as error:
            self.end(error)

    async def _read(self) -> None:
        partial = self._input_frame
        try:
            while not self.done.is_set():
                chunk = await self.reader.read(_READ_CHUNK_BYTES)
                if not chunk:
                    if partial:
                        raise ValueError("unterminated process frame")
                    self.end()
                    return
                for index, fragment in enumerate(chunk.split(b"\n")):
                    if index:
                        self._deliver(parse_json(bytes(partial)))
                        partial.clear()
                    partial.extend(fragment)
                    self._check_input_frame()
        except asyncio.CancelledError:
            pass
        except Exception as error:
            self.end(error)
        finally:
            partial.clear()

    def _deliver(self, message: object) -> None:
        if type(message) is not dict:
            raise ValueError("process frame must be an object")
        if "method" not in message:
            wire_shape(message, "failure" if "error" in message else "result")
            number = _number(message["id"])
            if number > self._next or message["id"] not in self._pending:
                raise ValueError("duplicate or unknown process response")
            if "error" in message:
                error = message["error"]
                wire_shape(error, "problem")
                if type(error["message"]) is not str:
                    raise ValueError("invalid process error message")
                reply = ProcessError(error["code"], error["message"])
            else:
                reply = message["result"]
            self._pending.pop(message["id"]).set_result(reply)
            return
        method = message["method"]
        if type(method) is not str or not method or type(message.get("params")) is not dict:
            raise ValueError("invalid process method or params")
        if "id" not in message:
            wire_shape(message, "cancel")
            wire_shape(message["params"], "cancelled")
            _number(message["params"]["id"])
            if method != WIRE["methods"]["cancel"]:
                raise ValueError("unknown process notification")
            running = self._running.get(message["params"]["id"])
            if running:
                running[0].set()
            return
        wire_shape(message, "request")
        number = _number(message["id"])
        if method == WIRE["methods"]["cancel"] or number <= self._last:
            raise ValueError("process request identity did not increase")
        self._last = number
        if len(self._running) >= WIRE["maxInFlight"]:
            self.send(_failure(message["id"], ProcessError(WIRE["errors"]["capacity"], "too many active calls")))
            return
        event = asyncio.Event()
        # A synchronous handler can finish and release its slot on its first turn.
        task = asyncio.Task(self._respond(message, event), eager_start=False)
        self._running[message["id"]] = (event, task)

    async def _respond(self, request: dict, cancelled: asyncio.Event) -> None:
        identity = request["id"]
        try:
            result = await self.dispatch(request["method"], request["params"], cancelled)
            reply = {"id": identity, "result": result}
        except asyncio.CancelledError:
            reply = _failure(identity, ProcessError(WIRE["errors"]["cancelled"], "request cancelled"))
        except _Refusal as error:
            reply = _failure(identity, error)
        except Exception:
            reply = _failure(identity, _unknown())
        finally:
            self._running.pop(identity)
        if not self.done.is_set():
            try:
                self.send(reply)
            except Exception as error:
                self.end(error)

    async def request(self, method: str, params: dict, cancelled: asyncio.Event) -> object:
        if cancelled.is_set() or asyncio.current_task().cancelling():
            raise asyncio.CancelledError
        if len(self._pending) >= WIRE["maxInFlight"] or self._next == _MAX_REQUEST_ID:
            raise _Refusal(WIRE["errors"]["capacity"], "request limit reached")
        number = self._next + 1
        identity = str(number)
        future = asyncio.get_running_loop().create_future()
        self.send({"id": identity, "method": method, "params": params})
        self._next = number
        self._pending[identity] = future
        wait = asyncio.create_task(cancelled.wait())
        try:
            await asyncio.wait((future, wait), return_when=asyncio.FIRST_COMPLETED)
            if not future.done():
                raise asyncio.CancelledError
        except asyncio.CancelledError as error:
            if not future.done():
                try:
                    self.send({"method": WIRE["methods"]["cancel"], "params": {"id": identity}})
                except Exception as send_error:
                    self.end(send_error)
                # Keep this request's slot until its original response or EOF.
                raise ProcessError(WIRE["errors"]["cancelled"], "request cancelled after dispatch") from error
        finally:
            await _stop_cancellation_observer(wait)
        reply = future.result()
        if isinstance(reply, ProcessError):
            raise reply
        return reply
