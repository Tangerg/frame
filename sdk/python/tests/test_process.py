import asyncio
import os
from pathlib import Path
import sys
import unittest
from unittest.mock import Mock

from frame_sdk import CallContext, Capability, Prepared, ProcessError, Remote, Unit, parse_json, serve, stringify_json
from frame_sdk._peer import Peer, _Refusal
from frame_sdk._profile import CONTRACT, WIRE, WIRE_PROFILE
from frame_sdk.process import _Instance, _Phase


class InstalledProcessTests(unittest.IsolatedAsyncioTestCase):
    async def asyncSetUp(self):
        read_fd, self.release_fd = os.pipe()
        environment = {**os.environ, "FRAME_TEST_RELEASE_FD": str(read_fd)}
        self.child = await asyncio.create_subprocess_exec(sys.executable, str(Path(__file__).with_name("worker.py")),
                                                        stdin=asyncio.subprocess.PIPE, stdout=asyncio.subprocess.PIPE,
                                                        stderr=asyncio.subprocess.PIPE, pass_fds=(read_fd,), env=environment)
        os.close(read_fd)

        async def reject(method, params, cancelled):
            raise _Refusal(WIRE["errors"]["closed"], "no imports are approved")

        self.peer = Peer(self.child.stdout, self.child.stdin, reject)
        self.peer.start()
        self.never = asyncio.Event()

    async def asyncTearDown(self):
        os.close(self.release_fd)
        self.peer.end()
        try:
            await asyncio.wait_for(self.peer.join(), 5)
            await asyncio.wait_for(self.child.wait(), 5)
        except TimeoutError:
            self.child.kill()
            await self.child.wait()
            raise
        diagnostics = (await self.child.stderr.read()).decode()
        self.assertEqual(self.child.returncode, 0, diagnostics)

    async def request(self, method, params, cancel=None):
        return await asyncio.wait_for(self.peer.request(method, params, cancel or self.never), 5)

    async def start(self):
        description = await self.request("hello", {"protocol": WIRE_PROFILE["protocol"], "maxFrameBytes": WIRE["maxFrameBytes"]})
        self.assertEqual(description["unit"], "fixture")
        self.assertEqual(description["protocol"], WIRE_PROFILE["protocol"])
        self.assertEqual(description["imports"], {})
        self.assertTrue(await self.request("prepare", {"imports": {}}))
        self.assertTrue(await self.request("activate", {}))

    async def call(self, member, value="input", cancel=None, **extra):
        return await self.request("call", {"handle": "service", "member": member, "input": value, **extra}, cancel)

    async def test_handshake_exact_slots_and_dispatch_classification(self):
        with self.assertRaises(ProcessError) as failure:
            await self.call("echo")
        self.assertEqual(failure.exception.code, "closed")
        await self.request("hello", {"protocol": WIRE_PROFILE["protocol"], "maxFrameBytes": 65536})
        with self.assertRaises(ProcessError) as failure:
            await self.request("prepare", {"imports": {"unapproved": []}})
        self.assertEqual(failure.exception.code, "contract_mismatch")
        self.assertTrue(await self.request("prepare", {"imports": {}}))
        self.assertTrue(await self.request("activate", {}))
        self.assertEqual(await self.call("echo", "hello 😀"), "hello 😀")
        for kwargs in ({"commandID": None}, {"commandID": ""}, {"stream": "token"}):
            with self.subTest(kwargs=kwargs), self.assertRaises(ProcessError) as failure:
                await self.call("echo", **kwargs)
            self.assertEqual(failure.exception.code, "contract_mismatch")
        for member in ("bad", "spoof"):
            with self.subTest(member=member), self.assertRaises(ProcessError) as failure:
                await self.call(member)
            self.assertTrue(failure.exception.outcome_unknown)
            self.assertEqual(failure.exception.code, "outcome_unknown")
        with self.assertRaises(ProcessError) as failure:
            await self.call("echo", None)
        self.assertEqual(failure.exception.code, "contract_mismatch")
        self.assertTrue(await self.request("close", {}))

    async def test_cancel_keeps_original_work_until_close_joins_it(self):
        await self.start()
        cancelled = asyncio.Event()
        waiting = asyncio.create_task(self.call("wait", cancel=cancelled))
        self.assertEqual(await self.call("status"), "started")
        cancelled.set()
        with self.assertRaises(ProcessError) as failure:
            await waiting
        self.assertEqual(failure.exception.code, "cancelled")
        self.assertTrue(failure.exception.outcome_unknown)
        self.assertEqual(len(self.peer._pending), 1)
        closing = asyncio.create_task(self.peer.request("close", {}, self.never))
        await asyncio.sleep(0)
        # This round trip proves close was received before releasing the
        # original handler. The serving loop remains duplex while it joins.
        with self.assertRaises(ProcessError) as failure:
            await self.call("echo")
        self.assertEqual(failure.exception.code, "closed")
        self.assertFalse(closing.done())
        os.write(self.release_fd, b"x")
        self.assertTrue(await closing)
        self.assertEqual(len(self.peer._pending), 0)

    async def test_cancel_before_dispatch_keeps_request_identity(self):
        await self.start()
        cancelled = asyncio.Event()
        cancelled.set()
        before = self.peer._next
        with self.assertRaises(asyncio.CancelledError):
            await self.peer.request("call", {"handle": "service", "member": "echo", "input": "x"}, cancelled)
        self.assertEqual(self.peer._next, before)
        self.assertEqual(await self.call("echo"), "input")
        self.assertTrue(await self.request("close", {}))

    async def test_handler_cannot_join_its_own_retirement(self):
        await self.start()
        with self.assertRaises(ProcessError) as failure:
            await self.call("retire")
        self.assertTrue(failure.exception.outcome_unknown)
        with self.assertRaises(ProcessError) as failure:
            await self.call("echo")
        self.assertEqual(failure.exception.code, "closed")
        self.assertTrue(await self.request("close", {}))
        self.assertTrue(await self.request("close", {}))


class UnitDeclarationTests(unittest.TestCase):
    def setUp(self):
        self.capability = Capability({"protocol": CONTRACT["protocol"], "reference": "test.declared", "methods": [
            {"name": "echo", "kind": "query", "description": "", "input": {"type": "string"}, "output": {"type": "string"}}]})

    def test_accepts_any_mapping_including_a_published_unit_view(self):
        first = Unit("first", {}, {"service": self.capability}, lambda _: Prepared({}))
        second = Unit("second", first.imports, first.exports, lambda _: Prepared({}))
        self.assertEqual(dict(second.exports), {"service": self.capability})

    def test_publishes_a_copy_the_caller_cannot_change(self):
        exports = {"service": self.capability}
        unit = Unit("owned", {}, exports, lambda _: Prepared({}))
        exports["late"] = self.capability
        self.assertEqual(list(unit.exports), ["service"])
        with self.assertRaises(TypeError):
            unit.exports["late"] = self.capability

    def test_rejects_a_value_that_is_not_a_mapping(self):
        with self.assertRaises(ValueError):
            Unit("listed", [], {}, lambda _: Prepared({}))
        with self.assertRaises(ValueError):
            Unit("unpublished", {}, {"service": object()}, lambda _: Prepared({}))


class EagerSchedulingTests(unittest.IsolatedAsyncioTestCase):
    async def asyncSetUp(self):
        loop = asyncio.get_running_loop()
        self.addCleanup(loop.set_task_factory, loop.get_task_factory())
        loop.set_task_factory(asyncio.eager_task_factory)

    async def test_immediate_handshake_reaches_its_caller(self):
        reader = asyncio.StreamReader()
        writer = Mock(spec=asyncio.StreamWriter)
        replies = asyncio.Queue()
        writer.write.side_effect = replies.put_nowait
        serving = asyncio.create_task(serve(Unit("immediate", {}, {}, lambda _: Prepared({})), reader, writer))
        try:
            request = {"id": "1", "method": WIRE["methods"]["hello"],
                       "params": {"protocol": WIRE_PROFILE["protocol"], "maxFrameBytes": WIRE["maxFrameBytes"]}}
            reader.feed_data(stringify_json(request).encode() + b"\n")
            reply = parse_json(await asyncio.wait_for(replies.get(), 1))
            self.assertEqual((reply["id"], reply["result"]["unit"]), ("1", "immediate"))
        finally:
            reader.feed_eof()
            await serving

    async def test_buffered_eof_joins_both_io_tasks(self):
        reader = asyncio.StreamReader()
        reader.feed_eof()
        peer = Peer(reader, Mock(spec=asyncio.StreamWriter), None)
        peer.start()
        await asyncio.wait_for(peer.join(), 1)
        self.assertTrue(peer.done.is_set())

    async def test_negotiation_retires_an_already_buffered_oversized_prefix(self):
        reader = asyncio.StreamReader()
        writer = Mock(spec=asyncio.StreamWriter)
        serving = asyncio.create_task(serve(Unit("fragment", {}, {}, lambda _: Prepared({})), reader, writer))
        limit = 512
        request = {"id": "1", "method": WIRE["methods"]["hello"],
                   "params": {"protocol": WIRE_PROFILE["protocol"], "maxFrameBytes": limit}}
        reader.feed_data(stringify_json(request).encode() + b"\n" + b" " * limit)
        try:
            with self.assertRaisesRegex(ValueError, "incoming frame exceeds limit"):
                await asyncio.wait_for(asyncio.shield(serving), 1)
        finally:
            if not serving.done():
                serving.cancel()
                await asyncio.gather(serving, return_exceptions=True)


class ServingOwnershipTests(unittest.IsolatedAsyncioTestCase):
    async def test_repeated_serve_cancellation_joins_the_original_handler(self):
        started, release, exited = asyncio.Event(), asyncio.Event(), asyncio.Event()
        contract = Capability({"protocol": CONTRACT["protocol"], "reference": "test.owned", "methods": [
            {"name": "wait", "kind": "query", "description": "", "input": {"type": "string"}, "output": {"type": "string"}}]})

        async def handler(value, context):
            started.set()
            await context.wait_cancelled()
            await release.wait()
            exited.set()
            return value

        unit = Unit("owned", {}, {"service": contract}, lambda setup: Prepared({"service": {"wait": handler}}))
        serving = asyncio.get_running_loop().create_future()

        def connected(reader, writer):
            serving.set_result(asyncio.create_task(serve(unit, reader, writer)))

        server = await asyncio.start_server(connected, "127.0.0.1", 0)
        reader, writer = await asyncio.open_connection("127.0.0.1", server.sockets[0].getsockname()[1])

        async def reject(*_):
            raise _Refusal("closed", "no imports")

        peer = Peer(reader, writer, reject)
        peer.start()
        owner = await serving
        never = asyncio.Event()
        try:
            await peer.request("hello", {"protocol": WIRE_PROFILE["protocol"], "maxFrameBytes": WIRE["maxFrameBytes"]}, never)
            await peer.request("prepare", {"imports": {}}, never)
            await peer.request("activate", {}, never)
            pending = asyncio.create_task(peer.request("call", {"handle": "service", "member": "wait", "input": "x"}, never))
            await asyncio.wait_for(started.wait(), 3)
            owner.cancel()
            with self.assertRaises(ProcessError) as failure:
                await asyncio.wait_for(pending, 3)
            self.assertTrue(failure.exception.outcome_unknown)
            owner.cancel()
            await asyncio.sleep(0)
            self.assertFalse(owner.done())
            self.assertFalse(exited.is_set())
            release.set()
            result, = await asyncio.wait_for(asyncio.gather(owner, return_exceptions=True), 3)
            self.assertIsInstance(result, asyncio.CancelledError)
            self.assertTrue(exited.is_set())
        finally:
            release.set()
            peer.end()
            await peer.join()
            owner.cancel()
            await asyncio.gather(owner, return_exceptions=True)
            server.close()
            await server.wait_closed()


class InvocationOutcomeTests(unittest.IsolatedAsyncioTestCase):
    async def test_pending_requests_keep_the_original_transport_failure(self):
        accepted = asyncio.get_running_loop().create_future()

        def connected(reader, writer):
            accepted.set_result((reader, writer))

        async with await asyncio.start_server(connected, "127.0.0.1", 0) as server:
            reader, writer = await asyncio.open_connection("127.0.0.1", server.sockets[0].getsockname()[1])
            remote_reader, remote_writer = await accepted
            peer = Peer(reader, writer, None)
            peer.start()
            requests = [asyncio.create_task(peer.request("call", {}, asyncio.Event())) for _ in range(2)]
            try:
                for _ in requests:
                    self.assertTrue(await asyncio.wait_for(remote_reader.readline(), 3))
                remote_writer.write(b"[]\n")
                await remote_writer.drain()
                results = await asyncio.wait_for(asyncio.gather(*requests, return_exceptions=True), 3)
                self.assertIsInstance(peer.cause, ValueError)
                for failure in results:
                    self.assertIsInstance(failure, ProcessError)
                    self.assertTrue(failure.outcome_unknown)
                    self.assertIs(failure.__cause__, peer.cause)
                first, second = results
                self.assertIsNot(first, second)
            finally:
                peer.end()
                await peer.join()
                await asyncio.gather(*requests, return_exceptions=True)
                remote_writer.close()
                await remote_writer.wait_closed()

    async def test_later_cancellation_cannot_replace_dispatch_evidence_or_a_reply(self):
        contract = Capability({"protocol": CONTRACT["protocol"], "reference": "test.original", "methods": [
            {"name": "write", "kind": "command", "description": "", "input": {"type": "string"}, "output": {"type": "string"}}]})
        for remote in (False, True):
            for confirmed in (False, True):
                with self.subTest(remote=remote, confirmed=confirmed):
                    # The output queue is the actual dispatch boundary. Holding
                    # its writer gives the test deterministic control of replies.
                    peer = Peer(None, None, None)
                    instance = _Instance(Unit("outcome", {}, {}, lambda _: Prepared({})))
                    instance.peer, instance.phase = peer, _Phase.ACTIVE
                    if remote:
                        call = Remote(instance, "approved", contract).invoke("write", "effect", command_id="original",
                                                                           context=CallContext(asyncio.Event(), "original"))
                    else:
                        call = peer.request("call", {"handle": "approved", "member": "write", "input": "effect", "commandID": "original"}, asyncio.Event())
                    original = asyncio.create_task(call)
                    await asyncio.sleep(0)
                    self.assertEqual(peer._out.qsize(), 1)
                    self.assertEqual(len(peer._pending), 1)
                    if confirmed:
                        peer._deliver({"id": "1", "result": "confirmed"})
                    for _ in range(3):
                        original.cancel()
                        await asyncio.sleep(0)
                    if confirmed:
                        self.assertEqual(await original, "confirmed")
                    else:
                        with self.assertRaises(ProcessError) as failure:
                            await original
                        self.assertEqual(failure.exception.code, "cancelled")
                        self.assertTrue(failure.exception.outcome_unknown)
                        self.assertEqual(len(peer._pending), 1)
                        peer._deliver({"id": "1", "error": {"code": "cancelled", "message": "original exited"}})
                    self.assertEqual(len(peer._pending), 0)
                    self.assertFalse(instance.life._work)

    async def test_retirement_joins_the_call_without_joining_its_caller(self):
        contract = Capability({"protocol": CONTRACT["protocol"], "reference": "test.borrowed", "methods": [
            {"name": "read", "kind": "query", "description": "", "input": {"type": "string"}, "output": {"type": "string"}}]})
        instance = _Instance(Unit("borrowed", {}, {}, lambda _: Prepared({})))
        peer = instance.peer = Peer(None, None, None)
        instance.phase = _Phase.ACTIVE
        return_from_caller = asyncio.Event()

        async def caller():
            with self.assertRaises(ProcessError) as stopped:
                await Remote(instance, "approved", contract).invoke("read", "input")
            self.assertTrue(stopped.exception.outcome_unknown)
            await return_from_caller.wait()

        original = asyncio.create_task(caller())
        try:
            await asyncio.wait_for(peer._out.get(), 1)
            await asyncio.wait_for(instance.life.close(), 1)
            self.assertFalse(original.done())
            self.assertFalse(instance.life._work)
            peer._deliver({"id": "1", "result": "late reply"})
        finally:
            return_from_caller.set()
            await asyncio.wait_for(original, 1)


if __name__ == "__main__":
    unittest.main()
