"""Source resolution shared by Python build and schema commands."""

import re
from pathlib import Path
from unicodedata import category

_IDENTIFIER = r"[A-Za-z_][A-Za-z_0-9]*"
_MODULE = re.compile(rf"{_IDENTIFIER}(?:\.{_IDENTIFIER})+")


def resolve_package_entry(entry: str, root: str | None) -> tuple[str, str]:
    """Return the canonical package root and source, or empty strings in file mode."""
    module = entry.rsplit(":", 1)[0].strip()
    dotted = not module.endswith(".py") and _MODULE.fullmatch(module)
    if root is None:
        if dotted and not Path(module).exists():
            raise ValueError("Dotted module entries require --path ROOT")
        return "", ""
    if not dotted:
        raise ValueError("--path requires a module inside a package such as pkg.hello")
    if not root:
        raise ValueError("--path requires a package directory")
    directory = Path(root).resolve()
    source = directory.joinpath(*module.split(".")).with_suffix(".py").resolve()
    if not directory.is_dir():
        raise ValueError(f"Package root is not a directory: {root}")
    if not source.is_relative_to(directory) or not source.is_file():
        raise ValueError(f"Module {module!r} must resolve to a Python file inside {directory}")
    return str(directory), str(source)


def artifact_basename(name: str) -> str:
    if (
        name in {"", ".", ".."}
        or any(c in "/\\:" or category(c) == "Cc" for c in name)
    ):
        raise ValueError(f"Invalid entry point name for an output filename: {name!r}; use --output FILE")
    return f"{name}.wasm"
