"""Small, literal speech inputs shared by validation and the network contract.

Validation never rewrites, trims, normalizes, fetches a URL, or invokes an
agent. The Gateway must independently prove that its presentation normalizer
and URL filter also leave the original text unchanged.
"""
from __future__ import annotations

import hashlib
import re
import unicodedata


MAX_TEXT_CHARACTERS = 80
MAX_TEXT_BYTES = 320


def text_facts(text):
    if not isinstance(text, str) or not 1 <= len(text) <= MAX_TEXT_CHARACTERS:
        raise ValueError("Speech needs a short literal text")
    if text != text.strip() or any(unicodedata.category(c)[0] == "C" or
                                   unicodedata.category(c) in {"Zl", "Zp"} for c in text):
        raise ValueError("Speech contains whitespace or control markup")
    if any(c in text for c in "<>[]{}*_`~|\\/#&") or re.search(r"(?:[a-z][a-z0-9+.-]*://|www\.)", text, re.I):
        raise ValueError("Speech must be plain text without URLs or markup")
    raw = text.encode("utf-8", errors="strict")
    if len(raw) > MAX_TEXT_BYTES:
        raise ValueError("Speech text exceeds the UTF-8 limit")
    return {"text_sha256": hashlib.sha256(raw).hexdigest(),
            "text_characters": len(text), "text_utf8_bytes": len(raw)}


def parameter_record(params):
    if not isinstance(params, dict) or set(params) != {"text"}:
        raise ValueError("Speech accepts only literal text")
    return {"version": 1, "parameters": dict(params), **text_facts(params["text"])}


def original_parameters(record):
    if (not isinstance(record, dict) or type(record.get("version")) is not int or
            record["version"] != 1 or set(record) != {"version", "parameters", "text_sha256",
                                                     "text_characters", "text_utf8_bytes"}):
        raise ValueError("Invalid saved speech parameters")
    expected = parameter_record(record["parameters"])
    if record != expected or any(type(record[k]) is not int for k in ("text_characters", "text_utf8_bytes")):
        raise ValueError("Saved speech text hash does not match")
    return record["parameters"]
