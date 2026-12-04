"""Chunk deliveries belong to their original invocation."""

import asyncio
from collections.abc import Awaitable, Callable
from contextlib import asynccontextmanager

from ._peer import ProcessError, _stop_cancellation_observer
from ._profile import WIRE


class StreamFailure(ProcessError):
    def __init__(self, cause: BaseException):
        super().__init__(WIRE["errors"]["unknown"], "stream delivery did not complete")
        self.__cause__ = cause


async def forward_cancellation(source: asyncio.Event, destination: asyncio.Event) -> None:
    await source.wait()
    destination.set()


class StreamCall:
    def __init__(self, cancellation: asyncio.Event):
        self.cancellation = cancellation
        self._pending: asyncio.Future[None] | None = None
        self._failure: StreamFailure | None = None
        self._closed = False

    def _fail(self, cause: BaseException) -> StreamFailure:
        if self._failure is None:
            self._failure = StreamFailure(cause)
            self.cancellation.set()
        return self._failure

    async def deliver(self, work: Callable[[], Awaitable[None]], wait: asyncio.Event | None = None) -> None:
        if self._closed:
            raise ProcessError(WIRE["errors"]["closed"], "stream is closed")
        if self._pending is not None:
            raise self._fail(RuntimeError("concurrent chunk delivery"))
        if self._failure is not None:
            raise self._failure
        self._pending = finished = asyncio.get_running_loop().create_future()
        forward = None
        try:
            if wait is not None:
                if wait.is_set():
                    self.cancellation.set()
                else:
                    forward = asyncio.create_task(forward_cancellation(wait, self.cancellation))
            if self.cancellation.is_set():
                raise asyncio.CancelledError
            await work()
            if self.cancellation.is_set() or (wait is not None and wait.is_set()):
                raise asyncio.CancelledError
        except (asyncio.CancelledError, Exception) as error:
            raise self._fail(error)
        finally:
            if forward is not None:
                await _stop_cancellation_observer(forward)
            self._pending = None
            finished.set_result(None)

    @asynccontextmanager
    async def run(self):
        request_error = None
        try:
            yield
        except (asyncio.CancelledError, Exception) as error:
            request_error = error
        finally:
            self._closed = True
            if pending := self._pending:
                self._fail(RuntimeError("stream ended with pending delivery"))
                while not pending.done():
                    try:
                        await asyncio.shield(pending)
                    except asyncio.CancelledError:
                        continue
        if self._failure is not None:
            raise self._failure
        if request_error is not None:
            raise request_error
