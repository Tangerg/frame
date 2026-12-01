import asyncio
import os
from pathlib import Path

from frame_sdk import Capability, Prepared, Unit, parse_json, serve_stdio

service = Capability(parse_json(Path("service.json").read_bytes(), descriptor=True))


def prepare(setup):
    def greet(name, context):
        context.check_cancelled()
        return {"greeting": f"Hello, {name}", "pid": os.getpid()}

    return Prepared({"worker": {"greet": greet}})


asyncio.run(serve_stdio(Unit("worker", {}, {"worker": service}, prepare)))
