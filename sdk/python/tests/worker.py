"""Executable fixture for public SDK lifecycle and failure boundaries."""

import asyncio
import os

from frame_sdk import Capability, Prepared, ProcessError, Unit, serve_stdio
from frame_sdk._profile import CONTRACT


async def main():
    reader = asyncio.StreamReader()
    release = os.fdopen(int(os.environ["FRAME_TEST_RELEASE_FD"]), "rb", buffering=0)
    transport, _ = await asyncio.get_running_loop().connect_read_pipe(lambda: asyncio.StreamReaderProtocol(reader), release)
    descriptor = {"protocol": CONTRACT["protocol"], "reference": "test.process", "methods": [
        {"name": name, "kind": "query", "description": "", "input": {"type": "string"}, "output": {"type": "string"}}
        for name in ("echo", "wait", "status", "bad", "spoof", "retire")
    ]}
    capability = Capability(descriptor)
    started = asyncio.Event()

    def prepare(setup):
        def echo(value, context):
            return value

        async def wait(value, context):
            started.set()
            await context.wait_cancelled()
            # Cancellation alone does not release this original work. The test
            # controls its independent cleanup gate through another real pipe.
            await reader.readexactly(1)
            raise asyncio.CancelledError

        async def status(value, context):
            await started.wait()
            return "started"

        def bad(value, context):
            return None

        def spoof(value, context):
            raise ProcessError("invalid_request", "plugin cannot prove non-dispatch")

        async def retire(value, context):
            await setup.lifetime.close()
            return value

        handlers = {"echo": echo, "wait": wait, "status": status, "bad": bad, "spoof": spoof, "retire": retire}

        def activate(_):
            handlers.clear()

        return Prepared({"service": handlers}, activate)

    try:
        await serve_stdio(Unit("fixture", {}, {"service": capability}, prepare))
    finally:
        transport.close()


asyncio.run(main())
