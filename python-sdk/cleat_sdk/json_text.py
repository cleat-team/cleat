"""What an update handler returns: a JSON document, or nothing (cleat#4615).

The host fails an update whose handler result is not a JSON document (cleat#4611), and a Python
handler could return ``"done"`` with nothing to say so until the update ran. ``JsonText`` is a
``typing.NewType`` over ``str``: a handler declared ``Callable[[str], JsonText | None]`` that
returns a bare ``str`` is a type error under mypy WHEN THE CHECKER CAN SEE THE RETURN TYPE (a lambda,
or a def annotated with a return type: measured with mypy 2.4.1, which accepts a def with no
annotations or with no return annotation, because it infers ``Any``; pyright was not run), and the
two ways to make one check or encode what they are given:

    h.register_update_handler("claim", lambda p: json_text({"claimed": True}))  # a value, encoded once
    h.register_update_handler("name", lambda p: json_text("done"))              # the document "done"
    h.register_update_handler("have", lambda p: raw_json('{"ok":true}'))        # JSON text you already have, checked
    h.register_update_handler("none", lambda p: None)                           # no result: the promise resolves with null

``json_text("done")`` and ``raw_json("done")`` are different on purpose: the first is the JSON
string ``"done"``, the second raises, because ``done`` is not JSON. Text you already have is
wrapped once with ``raw_json`` and never encoded a second time.

THIS IS A STATIC CHECK AND NOTHING ELSE. ``NewType`` is erased at run time, so a handler that
returns a bare ``str`` still runs, and the host's check (cleat#4611) is what refuses it. Nothing
in this repository's CI runs a type checker over a user's workflow, so the guarantee is the one
the author's own mypy or pyright gives them.
"""

from __future__ import annotations

import json
from typing import Any, NewType, NoReturn

JsonText = NewType("JsonText", str)
"""A string that is a JSON document, or the empty string for no result. Build it with
:func:`json_text` or :func:`raw_json`, not by calling ``JsonText(...)`` on text you have not
checked: the constructor does not check."""


def _reject_constant(name: str) -> NoReturn:
    # json.loads accepts NaN, Infinity and -Infinity by default; the host's json.Valid does not.
    raise ValueError(f"{name} is not valid JSON")


def json_text(value: Any) -> JsonText:
    """Encode ``value`` as the result, once: ``json_text("done")`` is the document ``"done"``.

    Raises ``ValueError`` for a value that has no JSON form (NaN and infinite floats, a
    circular structure, a type ``json`` cannot encode).
    """
    try:
        return JsonText(json.dumps(value, allow_nan=False))
    except (TypeError, ValueError, RecursionError) as exc:
        raise ValueError(
            f"cleat: an update handler's result is not encodable as JSON: {exc}"
        ) from None


def raw_json(text: str) -> JsonText:
    """Wrap text that is already a JSON document, after checking that it is one.

    The text is not encoded again: ``raw_json('"a"')`` is the document ``"a"``, where
    ``json_text('"a"')`` is the document ``"\\"a\\""``. Raises ``ValueError`` if the text is not a
    JSON document. Nesting past about a thousand levels is refused, where the host accepts ten
    thousand: that errs toward refusing at the line that wrote the text.
    """
    if not isinstance(text, str):
        raise TypeError(
            f"cleat: raw_json takes JSON text (a str), got {type(text).__name__}; use json_text(value) to encode a value"
        )
    try:
        json.loads(text, parse_constant=_reject_constant)
    except (ValueError, RecursionError) as exc:
        raise ValueError(
            f"cleat: raw_json was given text that is not a JSON document ({exc}): {text!r} "
            "(use json_text(value) to encode a value)"
        ) from None
    return JsonText(text)
