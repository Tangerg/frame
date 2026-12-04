"""One owner for cancellation, background work, and cleanup."""

import asyncio
from collections.abc import Awaitable, Callable, Coroutine
from contextlib import contextmanager
from dataclasses import dataclass, field


@dataclass(frozen=True)
class CallContext:
    _cancellation: asyncio.Event
    command_id: str | None = None
    _emit: Callable[[object], Awaitable[None]] | None = field(default=None, repr=False)

    @property
    def cancelled(self) -> bool:
        return self._cancellation.is_set()

    async def wait_cancelled(self) -> None:
        await self._cancellation.wait()

    def check_cancelled(self) -> None:
        if self.cancelled:
            raise asyncio.CancelledError

    async def emit(self, value: object) -> None:
        if self._emit is None:
            raise ValueError("method is unary")
        await self._emit(value)


@dataclass(frozen=True)
class _Work:
    task: asyncio.Task
    cancellation: asyncio.Event
    finished: asyncio.Future


class Lifetime:
    def __init__(self):
        self._tasks: set[asyncio.Task] = set()
        self._work: set[_Work] = set()
        self._cleanups: list[Callable[[], Awaitable[None]]] = []
        self._close_task: asyncio.Task[BaseExceptionGroup | None] | None = None
        self._errors: list[BaseException] = []

    @property
    def closing(self) -> bool:
        return self._close_task is not None

    @contextmanager
    def _admit(self, cancelled: asyncio.Event):
        if self.closing:
            raise RuntimeError("lifetime is closing")
        if cancelled.is_set():
            raise asyncio.CancelledError
        work = _Work(asyncio.current_task(), cancelled, asyncio.get_running_loop().create_future())
        self._work.add(work)
        try:
            yield
        finally:
            self._work.remove(work)
            work.finished.set_result(None)

    def spawn(self, work: Coroutine[object, object, None]) -> asyncio.Task:
        if self.closing:
            if asyncio.iscoroutine(work):
                work.close()
            raise RuntimeError("lifetime is closing")
        # Owned tasks must be registered before author code can run, even on an eager loop.
        task = asyncio.Task(work)
        self._tasks.add(task)

        def finished(done: asyncio.Task):
            self._tasks.discard(done)
            if not done.cancelled() and (error := done.exception()) is not None:
                self._errors.append(error)
                self.begin_close()

        task.add_done_callback(finished)
        return task

    def cleanup(self, close: Callable[[], Awaitable[None]]) -> None:
        if self.closing or not callable(close):
            raise RuntimeError("cleanup requires an open lifetime and callable")
        self._cleanups.append(close)

    def begin_close(self) -> None:
        if self.closing:
            return
        # A cleanup callback can reenter the lifetime once the task starts.
        self._close_task = asyncio.Task(self._join())
        for work in self._work:
            work.cancellation.set()
        for task in self._tasks:
            task.cancel()

    async def close(self) -> None:
        current = asyncio.current_task()
        self.begin_close()
        if current is self._close_task:
            raise RuntimeError("cleanup cannot join its own lifetime")
        if current in self._tasks or any(work.task is current for work in self._work):
            raise RuntimeError("owned work must use begin_close and return instead of joining itself")
        if error := await asyncio.shield(self._close_task):
            raise error

    async def _join(self) -> BaseExceptionGroup | None:
        if self._work:
            # A borrowed call can finish while its enclosing task keeps running.
            await asyncio.gather(*(work.finished for work in self._work))
        if self._tasks:
            await asyncio.gather(*self._tasks, return_exceptions=True)
        while self._cleanups:
            try:
                await self._cleanups.pop()()
            except (asyncio.CancelledError, Exception) as error:
                self._errors.append(error)
        if self._errors:
            return BaseExceptionGroup("lifetime work or cleanup failed", self._errors)
        return None
