import asyncio
import unittest

from frame_sdk import Capability, Prepared, ProcessError, Remote, Unit, parse_json
from frame_sdk._peer import Peer
from frame_sdk._profile import CONTRACT, WIRE
from frame_sdk.process import _Instance, _Phase


class ReceivedStreams(unittest.IsolatedAsyncioTestCase):
    async def open_stream(self, consume):
        capability = Capability({"protocol": CONTRACT["protocol"], "reference": "test.sections", "methods": [
            {"name": "read", "kind": "query", "description": "", "input": {"type": "string"},
             "output": {"type": "string"}, "stream": {"type": "string"}}]})
        instance = _Instance(Unit("reader", {}, {}, lambda _: Prepared({})))
        peer = instance.peer = Peer(None, None, instance.dispatch)
        instance.phase = _Phase.ACTIVE
        original = asyncio.create_task(Remote(instance, "sections", capability).invoke("read", "input", on_chunk=consume))
        request = parse_json(await asyncio.wait_for(peer._out.get(), 1))
        self.assertEqual(request["method"], WIRE["methods"]["call"])
        return instance, peer, original, request

    def send_chunk(self, peer, request, value):
        peer._deliver({"id": "1", "method": WIRE["methods"]["chunk"],
                       "params": {"stream": request["params"]["stream"], "value": value}})

    async def test_final_reply_joins_an_already_accepted_consumer(self):
        started, release = asyncio.Event(), asyncio.Event()
        delivery = asyncio.get_running_loop().create_future()

        async def consume(value, context):
            self.assertEqual(value, "original chunk")
            delivery.set_result(context)
            started.set()
            await release.wait()

        instance, peer, original, request = await self.open_stream(consume)
        try:
            self.send_chunk(peer, request, "original chunk")
            await asyncio.wait_for(started.wait(), 1)
            peer._deliver({"id": request["id"], "result": "premature final"})
            await asyncio.wait_for(delivery.result().wait_cancelled(), 1)
            closing = asyncio.create_task(instance.life.close())
            await asyncio.sleep(0)
            self.assertFalse(original.done())
            self.assertFalse(closing.done())
            release.set()
            with self.assertRaises(ProcessError) as failure:
                await asyncio.wait_for(original, 1)
            self.assertTrue(failure.exception.outcome_unknown)
            await asyncio.wait_for(closing, 1)
        finally:
            release.set()
            await asyncio.gather(original, return_exceptions=True)

    async def test_a_successful_final_cannot_overwrite_invalid_chunk(self):
        def consume(_value, _context):
            self.fail("an invalid chunk reached the author callback")

        instance, peer, original, request = await self.open_stream(consume)
        self.send_chunk(peer, request, 42)
        with self.assertRaises(ProcessError) as failure:
            await asyncio.wait_for(original, 1)
        self.assertEqual(failure.exception.code, WIRE["errors"]["unknown"])
        peer._deliver({"id": request["id"], "result": "late success"})
        await instance.life.close()
        self.assertFalse(instance._streams)
