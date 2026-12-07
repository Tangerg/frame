import asyncio
import os
from pathlib import Path
import unittest

from frame_sdk import Capability, JSONNumber, Lifetime, Method, MethodKind, Schema, SchemaMismatch, capture_json, digest_json, equal_json, parse_json, stringify_json
from frame_sdk._profile import CONTRACT, WIRE, WIRE_PROFILE, exact_fields, wire_shape


class SharedProfileTests(unittest.TestCase):
    def test_method_kinds_are_exactly_the_published_kinds(self):
        self.assertEqual([kind.value for kind in MethodKind], CONTRACT["descriptors"]["methodKinds"])

    def test_shared_schema_corpus_and_exact_identity(self):
        cases = parse_json((Path(os.environ["FRAME_PYTHON_CORPUS"]) / "schema-profile.json").read_bytes())
        for case in cases:
            with self.subTest(case["name"]):
                if not case["admitted"]:
                    with self.assertRaises((ValueError, TypeError)):
                        Schema(case["schema"])
                    continue
                schema = Schema(case["schema"])
                self.assertEqual(schema.digest, case["digest"])
                for value in case.get("accepts", []):
                    with self.subTest(value=value):
                        schema.admit(value)
                for value in case.get("rejects", []):
                    with self.subTest(value=value), self.assertRaises(SchemaMismatch):
                        schema.admit(value)

    def test_shared_sizes_preserve_numeric_lexemes(self):
        cases = parse_json((Path(os.environ["FRAME_PYTHON_CORPUS"]) / "schema_sizes.json").read_bytes())
        for case in cases:
            source = {"type": "array", "maxItems": JSONNumber(case["literal"])}
            with self.subTest(case["literal"]):
                if case["admitted"]:
                    self.assertEqual(Schema(source).digest, digest_json(source))
                else:
                    with self.assertRaises(ValueError):
                        Schema(source)

    def test_exact_values_and_python_bool_int_distinction(self):
        raw = (Path(os.environ["FRAME_PYTHON_CORPUS"]) / "values.json").read_bytes()
        values = parse_json(raw)
        self.assertEqual(parse_json(stringify_json(values)), values)
        self.assertFalse(equal_json(True, JSONNumber("1")))
        self.assertTrue(equal_json(JSONNumber("1e0"), JSONNumber("1.0")))
        self.assertNotEqual(digest_json(JSONNumber("1e0")), digest_json(JSONNumber("1.0")))
        for value in (True, False, None, "1"):
            with self.assertRaises(SchemaMismatch):
                Schema({"type": "integer"}).admit(value)
        with self.assertRaises(TypeError):
            stringify_json(0.1)

    def test_independent_schemas_keep_their_own_compiled_patterns(self):
        first = Schema({"patternProperties": {"^left$": {"pattern": "^one$"}}, "additionalProperties": False})
        second = Schema({"patternProperties": {"^right$": {"pattern": "^two$"}}, "additionalProperties": False})
        for schema, key, value, other in ((first, "left", "one", "two"), (second, "right", "two", "one")):
            self.assertEqual(schema.admit({key: value}), {key: value})
            with self.assertRaises(SchemaMismatch):
                schema.admit({key: other})
            with self.assertRaises(SchemaMismatch):
                schema.admit({"absent": value})

    def test_standalone_method_bounds_its_complete_descriptor(self):
        maximum = CONTRACT["limits"]["maxDescriptorBytes"]
        source = {"name": "read", "kind": "query", "description": "", "input": {"type": "string"}, "output": True}
        source["description"] = "x" * (maximum - len(stringify_json(source).encode()))
        self.assertEqual(Method(source).admit_input("ok"), "ok")
        with self.assertRaisesRegex(ValueError, "descriptor bytes"):
            Method({**source, "description": source["description"] + "x"})

        half = {"type": "string", "description": "x" * (maximum // 2)}
        source.update(description="", input=half, output=half)
        with self.assertRaisesRegex(ValueError, "descriptor bytes"):
            Method(source)
        with self.assertRaisesRegex(ValueError, "descriptor bytes"):
            Capability({"protocol": CONTRACT["protocol"], "reference": "records", "methods": [source]})

    def test_strict_documents_and_budget_before_recursion(self):
        for invalid in ('{"a":1,"a":2}', '{"a":1,"\\u0061":2}', 'NaN', 'Infinity',
                        '1 2', '"\\ud800"', '"\\udfff"', '1e4097', '[' * 65 + '0' + ']' * 65):
            with self.subTest(invalid=invalid), self.assertRaises((ValueError, UnicodeError)):
                parse_json(invalid)
        self.assertEqual(parse_json('"\\ud83d\\ude00"'), "😀")
        quoted = '\\"' + "[{" * 65
        self.assertEqual(parse_json('["' + quoted + '",[0]]'), ['"' + "[{" * 65, [JSONNumber("0")]])
        with self.assertRaises(ValueError):
            Schema({"$ref": "#"})
        with self.assertRaises(ValueError):
            Schema({"$ref": "https://example.invalid/schema"})
        cycle = []
        cycle.append(cycle)
        with self.assertRaises(ValueError):
            stringify_json(cycle)

    def test_captured_values_detach_aliases_and_retain_numeric_spelling(self):
        shared = [2, JSONNumber("1.00"), False]
        source = {"first": shared, "second": shared}
        for captured in (capture_json(source), Schema(True).admit(source)):
            self.assertEqual(stringify_json(captured), stringify_json(source))
            self.assertIs(type(captured["first"][0]), JSONNumber)
            self.assertIsNot(captured["first"][1], shared[1])
            captured["first"].clear()
            self.assertEqual(stringify_json(captured["second"]), "[2,1.00,false]")
            self.assertEqual(len(shared), 3)
        shared.append(source)
        with self.assertRaisesRegex(ValueError, "cyclic"):
            capture_json(source)

    def test_wire_shapes_are_the_generated_owner_projection(self):
        self.assertEqual(digest_json({key: val for key, val in WIRE_PROFILE.items() if key != "protocol"}), WIRE_PROFILE["protocol"])
        for name, shape in WIRE_PROFILE["shapes"].items():
            with self.subTest(shape=name):
                present = dict.fromkeys(shape["required"], None)
                wire_shape(present, name)
                for key in shape["required"]:
                    invalid = {k: v for k, v in present.items() if k != key}
                    with self.assertRaises(ValueError):
                        wire_shape(invalid, name)
                with self.assertRaises(ValueError):
                    wire_shape({**present, "unpublished-field": None}, name)
        with self.assertRaises(ValueError):
            exact_fields(None, ())

    def test_capability_captures_contract(self):
        source = {"protocol": CONTRACT["protocol"], "reference": "test.captured", "methods": [
            {"name": "query", "kind": "query", "description": "before", "input": {"type": "string"}, "output": {"type": "string"}},
            {"name": "command", "kind": "command", "description": "", "input": {"type": "string"}, "output": {"type": "string"}},
        ]}
        capability = Capability(source)
        before = capability.identity
        source["methods"][0]["input"] = True
        capability.descriptor["methods"].clear()
        self.assertEqual(capability.identity, before)
        capability.method("query").admit_input("ok")
        for invalid in (None, "", "id"):
            with self.assertRaises(ValueError):
                capability.method("query").admit_input("ok", invalid)
        for invalid in (None, "", "x" * 257, "\ud800"):
            with self.assertRaises((ValueError, UnicodeError)):
                capability.method("command").admit_input("ok", invalid)
        capability.method("command").admit_input("ok", "😀" * 256)
        source["methods"][0]["input"] = {"type": "string"}
        source["methods"][0]["stream"] = {"type": "integer"}
        streamed = Capability(source)
        self.assertNotEqual(streamed.identity, before)
        self.assertFalse(capability.method("query").streaming)
        self.assertTrue(streamed.method("query").streaming)
        self.assertEqual(streamed.method("query").admit_chunk(1), JSONNumber("1"))
        with self.assertRaises(SchemaMismatch):
            streamed.method("query").admit_chunk("1")

    def test_reference_and_instance_budgets_do_not_depend_on_python_recursion_limit(self):
        definitions = {str(i): {"not": {"$ref": f"#/$defs/{i + 1}"}} for i in range(30)}
        definitions["30"] = {"type": "object", "properties": {"next": {"$ref": "#/$defs/0"}}}
        schema = Schema({"$defs": definitions, "$ref": "#/$defs/0"})
        value = {}
        for _ in range(50):
            value = {"next": value}
        schema.admit(value)


class LifetimeOwnershipTests(unittest.IsolatedAsyncioTestCase):
    async def test_begin_close_releases_resources_without_a_joiner(self):
        lifetime = Lifetime()
        released = asyncio.Event()

        async def cleanup():
            self.assertFalse(released.is_set())
            released.set()

        lifetime.cleanup(cleanup)
        lifetime.begin_close()
        self.assertTrue(lifetime.closing)
        await asyncio.wait_for(released.wait(), 1)
        await lifetime.close()
        await lifetime.close()

    async def test_cleanup_cannot_join_its_own_retirement(self):
        lifetime = Lifetime()

        async def cleanup():
            with self.assertRaisesRegex(RuntimeError, "own lifetime"):
                await lifetime.close()

        lifetime.cleanup(cleanup)
        await asyncio.wait_for(lifetime.close(), 1)
        self.assertTrue(lifetime.closing)

    async def test_cancelled_cleanup_does_not_skip_other_owned_resources(self):
        lifetime = Lifetime()
        events = []

        async def first():
            events.append("released")

        async def last():
            events.append("cancelled")
            raise asyncio.CancelledError

        lifetime.cleanup(first)
        lifetime.cleanup(last)
        failures = []
        for _ in range(2):
            with self.assertRaises(BaseExceptionGroup) as failure:
                await lifetime.close()
            failures.append(failure.exception)
        self.assertEqual(events, ["cancelled", "released"])
        self.assertIs(failures[0], failures[1])
        self.assertIsInstance(failures[0].exceptions[0], asyncio.CancelledError)

    async def test_owned_background_task_cannot_join_itself(self):
        lifetime = Lifetime()
        rejected, exited = asyncio.Event(), asyncio.Event()

        async def owned():
            try:
                with self.assertRaisesRegex(RuntimeError, "begin_close"):
                    await lifetime.close()
                rejected.set()
            finally:
                exited.set()

        original = lifetime.spawn(owned())
        await asyncio.wait_for(asyncio.gather(original, return_exceptions=True), 1)
        self.assertTrue(rejected.is_set())
        self.assertTrue(exited.is_set())
        await asyncio.wait_for(lifetime.close(), 1)


if __name__ == "__main__":
    unittest.main()
