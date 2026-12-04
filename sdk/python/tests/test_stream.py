import asyncio
from pathlib import Path
import signal
import sys
import unittest

from frame_sdk import Capability, Prepared, ProcessError, Remote, Unit, parse_json
from frame_sdk._peer import Peer
from frame_sdk._profile import CONTRACT, WIRE, WIRE_PROFILE
from frame_sdk.process import _Instance, _Phase
from relay_worker import SECTIONS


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


class RelayedStreamTests(unittest.IsolatedAsyncioTestCase):
    """The relay worker consumes a stream this test serves as its Host."""

    async def asyncSetUp(self):
        self.child = await asyncio.create_subprocess_exec(sys.executable, str(Path(__file__).with_name("relay_worker.py")),
                                                        stdin=asyncio.subprocess.PIPE, stdout=asyncio.subprocess.PIPE,
                                                        stderr=asyncio.subprocess.PIPE)
        self.replies = []
        self.exit_code = 0
        self.peer = Peer(self.child.stdout, self.child.stdin, self.serve_sections)
        self.peer.start()
        self.never = asyncio.Event()

    async def asyncTearDown(self):
        self.peer.end()
        try:
            await asyncio.wait_for(self.peer.join(), 5)
            await asyncio.wait_for(self.child.wait(), 5)
        except TimeoutError:
            self.child.kill()
            await self.child.wait()
            raise
        diagnostics = (await self.child.stderr.read()).decode()
        self.assertEqual(self.child.returncode, self.exit_code, diagnostics)

    async def serve_sections(self, method, params, cancelled):
        self.assertEqual(method, WIRE["methods"]["call"])
        chunks, final = self.replies.pop(0)
        for chunk in chunks:
            try:
                await self.peer.request(WIRE["methods"]["chunk"], {"stream": params["stream"], "value": chunk}, self.never)
            except ProcessError:
                pass
        return final

    async def request(self, method, params):
        return await asyncio.wait_for(self.peer.request(method, params, self.never), 5)

    async def relay(self, value="document"):
        return await self.request("call", {"handle": "relay", "member": "relay", "input": value})

    async def start(self):
        await self.request("hello", {"protocol": WIRE_PROFILE["protocol"], "maxFrameBytes": WIRE["maxFrameBytes"]})
        contract = {"name": "test.sections", "version": "1", "digest": SECTIONS.identity, "kind": "service", "mode": "portable"}
        source = {"installationId": "provider", "release": "a" * 64, "unitId": "provider", "export": "sections", "contract": contract}
        self.assertTrue(await self.request("prepare", {"imports": {"sections": [{"handle": "sections", "source": source}]}}))
        self.assertTrue(await self.request("activate", {}))

    async def test_a_late_success_cannot_overwrite_an_invalid_chunk(self):
        await self.start()
        self.replies = [([42], "late success"), (["first"], "done")]
        self.assertEqual(await self.relay(), WIRE["errors"]["unknown"])
        self.assertEqual(await self.relay(), "first,done")
        self.assertTrue(await self.request("close", {}))

    async def test_interpreter_exit_from_a_handler_reaches_the_process(self):
        await self.start()
        self.exit_code = 7
        with self.assertRaises(ProcessError) as failure:
            await self.relay("exit-handler")
        self.assertTrue(failure.exception.outcome_unknown)
        self.assertEqual(await asyncio.wait_for(self.child.wait(), 5), self.exit_code)

    async def test_interpreter_interrupt_from_a_consumer_reaches_the_process(self):
        await self.start()
        self.exit_code = -signal.SIGINT
        self.replies = [(["chunk"], "late success")]
        with self.assertRaises(ProcessError) as failure:
            await self.relay("interrupt-consumer")
        self.assertTrue(failure.exception.outcome_unknown)
        self.assertEqual(await asyncio.wait_for(self.child.wait(), 5), self.exit_code)
