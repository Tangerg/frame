"""Frame profile admission and bounded traversal with jsonschema assertions."""

from dataclasses import dataclass, field
import re
from urllib.parse import unquote

from jsonschema import Draft202012Validator, ValidationError, validators

from ._profile import CONTRACT, LIMITS
from ._predicates import compile_pattern, valid_format
from .json import JSONNumber, capture_json, digest_json, equal_json, measure


_APPLICATORS = {"$ref", "allOf", "anyOf", "oneOf", "not", "if", "then", "else",
                "properties", "patternProperties", "additionalProperties", "propertyNames", "items", "contains"}


class SchemaMismatch(ValueError):
    """An admitted JSON value does not satisfy its admitted schema."""


@dataclass
class _Node:
    schema: object
    same: list[int] = field(default_factory=list)
    descend: list[int] = field(default_factory=list)
    local: int = 1
    unique: bool = False


def _token(text: str) -> str:
    return text.replace("~", "~0").replace("/", "~1")


class Schema:
    def __init__(self, source: object):
        document = capture_json(source, descriptor=True)
        self.digest = digest_json(document)
        nodes: list[_Node] = []
        paths: dict[str, int] = {}
        references: list[tuple[int, str]] = []
        patterns = {}
        keywords = CONTRACT["schema"]["keywords"]

        def visit(value: object, path: str) -> int:
            index = len(nodes)
            node = _Node(value)
            nodes.append(node)
            paths[path] = index
            if type(value) is bool:
                return index
            if type(value) is not dict:
                raise ValueError("schema must be an object or boolean")
            for key, child in value.items():
                declaration = keywords.get(key)
                if declaration is None:
                    raise ValueError("unsupported schema keyword: " + key)
                shape, children, edge = (declaration.get(k) for k in ("value", "children", "edge"))
                if shape == "string" and type(child) is not str or shape == "boolean" and type(child) is not bool or shape == "array" and type(child) is not list:
                    raise ValueError("invalid schema keyword value")
                if shape in ("number", "positive-number", "size"):
                    if type(child) is not JSONNumber:
                        raise ValueError("invalid numeric schema constraint")
                    number = child.fraction
                    if shape == "positive-number" and number <= 0:
                        raise ValueError("multipleOf must be positive")
                    if shape == "size" and (number.denominator != 1 or not 0 <= number <= LIMITS["maxSizeConstraint"]):
                        raise ValueError("invalid schema size")
                if shape == "types":
                    types = child if type(child) is list else [child]
                    if not types or any(type(t) is not str or t not in CONTRACT["schema"]["types"] for t in types) or len(types) != len(set(types)):
                        raise ValueError("invalid schema types")
                if shape == "required" and (type(child) is not list or any(type(k) is not str for k in child) or len(child) != len(set(child))):
                    raise ValueError("invalid required properties")
                if shape == "enum":
                    if type(child) is not list or not child:
                        raise ValueError("enum requires a nonempty array")
                    weight = measure(child).weight - 1
                    if (len(child) - 1) * weight > LIMITS["maxEqualityWork"]:
                        raise ValueError("schema equality work exceeds profile limit")
                    node.local += weight
                if key == "const":
                    node.local += measure(child).weight
                if key == "uniqueItems":
                    node.unique = child is True
                if key == "$schema" and child != CONTRACT["schema"]["dialect"]:
                    raise ValueError("unsupported schema dialect")
                if key == "format" and child not in CONTRACT["formats"].values():
                    raise ValueError("unsupported schema format")
                if key == "pattern":
                    patterns[child] = compile_pattern(child)
                if key == "$ref":
                    if child != "#" and not child.startswith("#/") or re.search(r"%(?![0-9a-fA-F]{2})", child):
                        raise ValueError("schema references must be local JSON pointers")
                    references.append((index, unquote(child[1:], errors="strict")))
                    if len(references) > LIMITS["maxReferences"]:
                        raise ValueError("schema references exceed profile limit")
                if children == "map":
                    if type(child) is not dict:
                        raise ValueError("schema map must be an object")
                    entries = [("/" + _token(name), sub) for name, sub in child.items()]
                    if key == "patternProperties":
                        for name in child:
                            patterns[name] = compile_pattern(name)
                elif children == "array":
                    if type(child) is not list or not child:
                        raise ValueError("composition requires a nonempty array")
                    entries = [("/" + str(i), sub) for i, sub in enumerate(child)]
                elif children == "schema":
                    entries = [("", child)]
                elif children is None:
                    entries = []
                else:
                    raise ValueError("unsupported schema profile traversal")
                for suffix, sub in entries:
                    target = visit(sub, path + "/" + _token(key) + suffix)
                    if edge == "same":
                        node.same.append(target)
                    elif edge == "descend":
                        node.descend.append(target)
                    elif edge is not None:
                        raise ValueError("unsupported schema profile edge")
            return index

        visit(document, "")
        targets = {}
        for index, path in references:
            if path not in paths:
                raise ValueError("unresolved schema reference")
            nodes[index].same.append(paths[path])
            targets[nodes[index].schema["$ref"]] = nodes[paths[path]].schema

        self._work, self._unique = _work(nodes)

        # Only this private projection changes sizes and dialect annotations.
        # Numeric spelling and declaration identity remain in the admitted source.
        for node in nodes:
            if type(node.schema) is dict:
                node.schema.pop("$schema", None)
                for key, value in node.schema.items():
                    if keywords[key].get("value") == "size":
                        node.schema[key] = int(value)

        def fail():
            yield ValidationError("value does not satisfy its portable schema")

        def numeric(keyword):
            def validate(_validator, bound, instance, _schema):
                if type(instance) is not JSONNumber:
                    return
                a, b = instance.fraction, bound.fraction
                valid = {"minimum": lambda: a >= b, "maximum": lambda: a <= b,
                         "exclusiveMinimum": lambda: a > b, "exclusiveMaximum": lambda: a < b,
                         "multipleOf": lambda: (a / b).denominator == 1}[keyword]()
                if not valid:
                    yield from fail()
            return validate

        def constant(_validator, expected, instance, _schema):
            if not equal_json(instance, expected):
                yield from fail()

        def enum(_validator, options, instance, _schema):
            if not any(equal_json(instance, option) for option in options):
                yield from fail()

        def unique(_validator, required, instance, _schema):
            if required and type(instance) is list and any(equal_json(a, b) for i, a in enumerate(instance) for b in instance[:i]):
                yield from fail()

        def pattern(_validator, source, instance, _schema):
            if type(instance) is str and patterns[source].search(instance) is None:
                yield from fail()

        def string_format(_validator, name, instance, _schema):
            if type(instance) is str and not valid_format(name, instance):
                yield from fail()

        hooks = {"enum": enum, "const": constant, "uniqueItems": unique,
                 "pattern": pattern, "format": string_format}
        for keyword in ("minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum", "multipleOf"):
            hooks[keyword] = numeric(keyword)
        checker = Draft202012Validator.TYPE_CHECKER.redefine_many({
            "number": lambda _c, v: type(v) is JSONNumber,
            "integer": lambda _c, v: type(v) is JSONNumber and v.fraction.denominator == 1,
            "boolean": lambda _c, v: type(v) is bool,
            "object": lambda _c, v: type(v) is dict,
        })
        engine = validators.extend(Draft202012Validator, hooks, type_checker=checker)
        for key, declaration in keywords.items():
            # Draft202012's if validator evaluates its then/else siblings.
            if not declaration.get("annotation") and key not in engine.VALIDATORS and key not in ("then", "else"):
                raise ValueError("unsupported schema profile assertion: " + key)
            if declaration.get("children") and not declaration.get("annotation") and key not in _APPLICATORS:
                raise ValueError("unsupported schema profile applicator: " + key)
        self._validator = engine(document)
        self._document, self._targets, self._patterns = document, targets, patterns

    def admit(self, value: object) -> object:
        captured = capture_json(value)
        size = measure(captured)
        if self._unique and size.equality > LIMITS["maxEqualityWork"]:
            raise ValueError("schema equality work exceeds profile limit")
        if self._work[size.depth] * (size.nodes + size.keys) > LIMITS["maxValidationWork"]:
            raise ValueError("schema validation work exceeds profile limit")
        if not _matches(self._validator, self._document, captured, self._targets, self._patterns):
            raise SchemaMismatch("value does not satisfy its schema")
        return captured


def _matches(validator, document, value, targets, patterns) -> bool:
    """Trampoline the admitted graph without borrowing Python's call-stack limit.

    The standard engine owns leaf assertions. Profile-approved applicators yield
    child evaluations to this stack, so legal recursive graphs can use the full
    shared instance/reference budgets without changing interpreter-wide limits.
    """
    def evaluate(schema, instance):
        if type(schema) is bool:
            return schema
        for key, constraint in schema.items():
            if key == "$ref":
                if not (yield (targets[constraint], instance)):
                    return False
            elif key == "allOf":
                for child in constraint:
                    if not (yield (child, instance)):
                        return False
            elif key in ("anyOf", "oneOf"):
                matches = 0
                for child in constraint:
                    matches += bool((yield (child, instance)))
                    if key == "anyOf" and matches:
                        break
                    if key == "oneOf" and matches > 1:
                        return False
                if matches != 1:
                    return False
            elif key == "not":
                if (yield (constraint, instance)):
                    return False
            elif key == "if":
                branch = "then" if (yield (constraint, instance)) else "else"
                if branch in schema and not (yield (schema[branch], instance)):
                    return False
            elif key in ("then", "else"):
                continue
            elif key == "properties" and type(instance) is dict:
                for name, child in constraint.items():
                    if name in instance and not (yield (child, instance[name])):
                        return False
            elif key == "patternProperties" and type(instance) is dict:
                for pattern, child in constraint.items():
                    for name, item in instance.items():
                        if patterns[pattern].search(name) and not (yield (child, item)):
                            return False
            elif key == "additionalProperties" and type(instance) is dict:
                for name, item in instance.items():
                    if name not in schema.get("properties", {}) and not any(patterns[p].search(name) for p in schema.get("patternProperties", {})):
                        if not (yield (constraint, item)):
                            return False
            elif key == "propertyNames" and type(instance) is dict:
                for name in instance:
                    if not (yield (constraint, name)):
                        return False
            elif key == "items" and type(instance) is list:
                for item in instance:
                    if not (yield (constraint, item)):
                        return False
            elif key == "contains" and type(instance) is list:
                contains = False
                for item in instance:
                    if (yield (constraint, item)):
                        contains = True
                        break
                if not contains:
                    return False
            elif not CONTRACT["schema"]["keywords"][key].get("children"):
                assertion = validator.VALIDATORS.get(key)
                if assertion is not None and next(assertion(validator, constraint, instance, schema), None) is not None:
                    return False
        return True

    stack, result = [evaluate(document, value)], None
    while stack:
        try:
            schema, instance = stack[-1].send(result)
            stack.append(evaluate(schema, instance))
            result = None
        except StopIteration as completed:
            stack.pop()
            result = completed.value
    return result


def _work(nodes: list[_Node]) -> tuple[list[int], bool]:
    state, expansion, depths, order = {}, {}, {}, []

    def expand(index: int, stack: int = 0):
        if stack > LIMITS["maxReferenceDepth"]:
            raise ValueError("same-value schema depth exceeds profile limit")
        if state.get(index) == 1:
            raise ValueError("schema cycle does not consume instance depth")
        if state.get(index) == 2:
            return
        state[index], expansion[index], depths[index] = 1, 1, 1
        for child in nodes[index].same:
            expand(child, stack + 1)
            expansion[index] += expansion[child]
            depths[index] = max(depths[index], 1 + depths[child])
            if expansion[index] > LIMITS["maxReferenceWork"] or depths[index] > LIMITS["maxReferenceDepth"]:
                raise ValueError("same-value schema expansion exceeds profile limit")
        state[index] = 2
        order.append(index)

    for i in range(len(nodes)):
        expand(i)
    work, previous = [], [0] * len(nodes)
    for depth in range(LIMITS["maxJSONDepth"] + 1):
        current = [0] * len(nodes)
        for i in order:
            node = nodes[i]
            cost = node.local + sum(current[j] for j in node.same)
            if depth:
                cost += sum(previous[j] for j in node.descend)
            current[i] = min(LIMITS["maxValidationWork"] + 1, cost)
        work.append(current[0])
        previous = current
    visited, queue, unique = set(), [0], False
    while queue:
        i = queue.pop()
        if i not in visited:
            visited.add(i)
            unique |= nodes[i].unique
            queue.extend(nodes[i].same + nodes[i].descend)
    return work, unique
