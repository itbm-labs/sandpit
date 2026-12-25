"""Add the JSON names of some fields to the generated models.

openapi-python-client adds "_" to the name of a field that is also a name of
Python, for example type_ for the JSON field type. This script gives each
such model a read-only property with the JSON name, so that event.type works
as the documentation of the API tells. The constructor and a change of the
field still use the name with "_". A keyword of Python, for example from,
cannot be the name of a property, so such a field has only the name with "_".

make sdk-generate runs it as a post hook of openapi-python-client.yaml, in
the folder of the generated code. Its argument is that folder.
"""

from __future__ import annotations

import keyword
import re
import sys
from pathlib import Path

FIELD = re.compile(r"^    ([a-z][a-z0-9_]*)_: (.+)$", re.MULTILINE)
FIELD_END = re.compile(r" = .*$")
TO_DICT = "    def to_dict(self) -> "
CLS = "cls: type[T]"
FUTURE = "from __future__ import annotations\n"


def add_names(source: str) -> str:
    """Return the source of a model with the properties."""
    head, mark, tail = source.partition(TO_DICT)
    fields = [(name, kind) for name, kind in FIELD.findall(head) if not keyword.iskeyword(name)]
    if not mark or not fields:
        return source
    props = "".join(
        f"    @property\n    def {name}(self) -> {FIELD_END.sub('', kind)}:\n"
        f'        """The JSON name of the field {name}_ (read-only)."""\n'
        f"        return self.{name}_\n\n"
        for name, kind in fields
    )
    source = head + props + mark + tail
    if any(name == "type" for name, _ in fields):
        # In the class, type is now the property.
        if CLS not in source or FUTURE not in source:
            raise SystemExit(f"json_names.py: a model has no {CLS!r}: change the script for the new generator")
        source = source.replace(CLS, "cls: builtins.type[T]").replace(FUTURE, FUTURE + "\nimport builtins", 1)
    return source


def main(args: list[str]) -> int:
    models = sorted(Path(args[0]).joinpath("models").glob("*.py")) if len(args) == 1 else []
    if not models:
        print("usage: json_names.py FOLDER, with the generated models in FOLDER/models", file=sys.stderr)
        return 2
    for path in models:
        source = path.read_text(encoding="utf-8")
        named = add_names(source)
        if named != source:
            path.write_text(named, encoding="utf-8")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
