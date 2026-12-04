"""Executable fixture whose export relays an imported stream through the public SDK."""

import asyncio

from frame_sdk import Capability, Prepared, ProcessError, Unit, serve_stdio
from frame_sdk._profile import CONTRACT

SECTIONS = Capability({"protocol": CONTRACT["protocol"], "reference": "test.sections", "methods": [
    {"name": "read", "kind": "query", "description": "", "input": {"type": "string"},
     "output": {"type": "string"}, "stream": {"type": "string"}}]})
RELAY = Capability({"protocol": CONTRACT["protocol"], "reference": "test.relay", "methods": [
    {"name": "relay", "kind": "query", "description": "", "input": {"type": "string"}, "output": {"type": "string"}}]})


def prepare(setup):
    (sections,) = setup.imports["sections"]

    async def relay(value, context):
        if value == "exit-handler":
            raise SystemExit(7)
        chunks = []

        def consume(chunk, _):
            if value == "interrupt-consumer":
                raise KeyboardInterrupt
            chunks.append(chunk)

        try:
            final = await sections.service.invoke("read", value, context=context,
                                                  on_chunk=consume)
        except ProcessError as failure:
            return failure.code
        return ",".join([*chunks, final])

    return Prepared({"relay": {"relay": relay}})


if __name__ == "__main__":
    asyncio.run(serve_stdio(Unit("relay", {"sections": SECTIONS}, {"relay": RELAY}, prepare)))
