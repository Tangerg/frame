"""HTML document authoring using Python's standard-library parser and Unicode data."""

import asyncio
import hashlib
from html.parser import HTMLParser
from pathlib import Path
import unicodedata

from frame_sdk import Capability, Prepared, Setup, Unit, parse_json, serve_stdio


class DocumentText(HTMLParser):
    def __init__(self):
        super().__init__(convert_charrefs=True)
        self.fragments = []
        self.headings = []
        self._heading = None
        self._hidden = 0

    def handle_starttag(self, tag, attrs):
        if tag in ("script", "style"):
            self._hidden += 1
        if tag in ("p", "div", "br", "li", "h1", "h2", "h3", "h4", "h5", "h6") and not self._hidden:
            self.fragments.append("\n")
        if tag in ("h1", "h2", "h3", "h4", "h5", "h6") and not self._hidden:
            self._heading = []

    def handle_endtag(self, tag):
        if tag in ("script", "style"):
            self._hidden = max(0, self._hidden - 1)
        if tag in ("h1", "h2", "h3", "h4", "h5", "h6") and self._heading is not None:
            self.headings.append(" ".join("".join(self._heading).split()))
            self._heading = None
        if tag in ("p", "div", "li", "h1", "h2", "h3", "h4", "h5", "h6") and not self._hidden:
            self.fragments.append("\n")

    def handle_data(self, text):
        if not self._hidden:
            self.fragments.append(text)
            if self._heading is not None:
                self._heading.append(text)


def analyze(html: str) -> dict:
    parser = DocumentText()
    parser.feed(html)
    parser.close()
    text = unicodedata.normalize("NFC", " ".join("".join(parser.fragments).split()))
    words, previous = 0, False
    for character in text:
        current = unicodedata.category(character)[0] in ("L", "N", "M")
        words += current and not previous
        previous = current
    return {"text": text, "characters": len(text), "words": words, "headings": parser.headings,
            "sha256": hashlib.sha256(text.encode("utf-8")).hexdigest()}


def unit() -> Unit:
    directory = Path(__file__).resolve().parent
    document = Capability(parse_json((directory / "document.json").read_bytes(), descriptor=True))
    store = Capability(parse_json((directory / "store.json").read_bytes(), descriptor=True))

    def prepare(setup: Setup) -> Prepared:
        providers = setup.imports["documents"]
        if len(providers) != 1:
            raise ValueError("document authoring requires exactly one approved store")
        documents = providers[0].service

        def query(value, context):
            context.check_cancelled()
            return analyze(value["html"])

        async def headings(value, context):
            matched = 0

            async def relay(section, delivery):
                nonlocal matched
                delivery.check_cancelled()
                for heading in analyze(section)["headings"]:
                    if heading.startswith(value["prefix"]):
                        await context.emit(heading)
                        matched += 1

            revision = await documents.invoke("scan", value["document"], context=context, on_chunk=relay)
            return {"revision": revision, "headings": matched}

        async def replace(value, context):
            context.check_cancelled()
            text = analyze(value["html"])["text"]
            return await documents.invoke("replace", {"document": value["document"], "text": text},
                                          command_id=context.command_id, context=context)

        return Prepared({"document": {"analyze": query, "headings": headings, "replace": replace}})

    return Unit("python-document", {"documents": store}, {"document": document}, prepare)


if __name__ == "__main__":
    asyncio.run(serve_stdio(unit()))
