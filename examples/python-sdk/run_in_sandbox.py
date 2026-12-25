#!/usr/bin/env python3
"""Run a command on a folder in a new sandbox, and list the changes.

Usage:

    python run_in_sandbox.py [--template IMAGE] FOLDER COMMAND [ARGUMENT...]

The sandbox gets the folder in review mode: the command sees the files, but
its changes stay in the sandbox. The program shows the output of the command
and the list of changed files. Then it removes the sandbox. The exit code is
the exit code of the command.

The daemon comes from SANDPIT_HOST, as for the CLI. The default is the local
daemon.
"""

from __future__ import annotations

import argparse
import codecs
import io
import secrets
import sys
from pathlib import Path
from typing import TextIO

from sandpit_sdk import Client, Code, SandpitError, SDKError


class CleanWriter(io.RawIOBase):
    """Writes the output of a sandbox to a terminal.

    The output is not trusted. A control character can move the cursor or
    change the title of the terminal, so the writer shows "?" for it.
    """

    def __init__(self, out: TextIO) -> None:
        self._out = out
        # A character can come in two parts.
        self._decoder = codecs.getincrementaldecoder("utf-8")(errors="replace")

    def writable(self) -> bool:
        return True

    def write(self, data: bytes) -> int:
        text = self._decoder.decode(bytes(data))
        self._out.write("".join(c if c.isprintable() or c in "\n\t" else "?" for c in text))
        self._out.flush()
        return len(data)


def run(client: Client, folder: Path, command: list[str], out: TextIO, template: str = "") -> int:
    """Run the command in a new sandbox, and return its exit code."""
    name = f"try-{secrets.token_hex(4)}"
    request = {
        "agent": "shell",
        "name": name,
        "workspace": str(folder.resolve()),
        "mode": "review",
        "start": True,
    }
    if template:
        request["template"] = template
    try:
        client.wait(client.create_sandbox(request).id)
        execution = client.create_exec(name, {"cmd": command})
        with client.attach(execution.id) as session:
            writer = CleanWriter(out)
            code = session.run(stdout=writer, stderr=writer)
        changes = client.sandbox_diff(name).changes
        print(f"Exit code {code}, {len(changes)} changed files:", file=out)
        for change in changes:
            # The path also comes from the sandbox. "!a" shows each special
            # character as an escape.
            print(f"  {change.kind} {change.path!a}", file=out)
        return code
    finally:
        try:
            client.wait(client.remove_sandbox(name, force=True).id)
        except SandpitError as error:
            # The daemon did not make the sandbox.
            if error.code != Code.NOT_FOUND:
                raise


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Run a command on a folder in a new sandbox, and list the changes.")
    parser.add_argument("--template", default="", help="the template image (default: the base template)")
    parser.add_argument("folder", type=Path, help="the folder that the command sees")
    parser.add_argument("command", nargs=argparse.REMAINDER, help="the command and its arguments")
    args = parser.parse_args(argv)
    if not args.command:
        parser.error("give a command")
    if not args.folder.is_dir():
        parser.error(f"{args.folder} is not a folder")
    try:
        with Client.from_env() as client:
            return run(client, args.folder, args.command, sys.stdout, args.template)
    except SDKError as error:
        print(f"error: {error}", file=sys.stderr)
        return 125


if __name__ == "__main__":
    sys.exit(main())
