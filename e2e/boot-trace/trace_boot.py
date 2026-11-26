#!/usr/bin/env python3
"""Collect a first-boot trial or import CSE datapoints. Never builds an image."""

import argparse
import json
import os
from pathlib import Path
import subprocess
import sys

from orchestrate import scale_and_collect
from milestones import import_cse
def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="action", required=True)
    collect = commands.add_parser(
        "collect", help="Read-only preflight by default; --execute explicitly scales +1",
    )
    collect.add_argument("--subscription", required=True)
    collect.add_argument("--resource-group", required=True)
    collect.add_argument("--cluster", required=True)
    collect.add_argument("--pool", required=True)
    collect.add_argument("--kubeconfig", required=True, type=Path)
    collect.add_argument("--context", required=True)
    collect.add_argument("--ssh-user", required=True)
    collect.add_argument("--ssh-config", type=Path)
    collect.add_argument("--backend", choices=("ftrace",), required=True)
    collect.add_argument("--output", type=Path, required=True)
    collect.add_argument("--timeout", type=int, default=900)
    collect.add_argument("--max-mib", type=int, default=512)
    collect.add_argument("--execute", action="store_true")
    collect.add_argument("--instrumentation-confirmed", action="store_true")
    cse = commands.add_parser("import-cse", help="Convert an exported CSE BootDatapoints object")
    cse.add_argument("input", type=Path)
    cse.add_argument("--output", type=Path, required=True, help="Typically BUNDLE/milestones.json")
    cse.add_argument("--timezone-offset", help="Explicit +/-HH:MM for ambiguous source timezone names")
    args = parser.parse_args(argv)
    try:
        os.umask(0o077)
        if args.action == "collect":
            scale_and_collect(args)
        elif args.action == "import-cse":
            result = import_cse(
                json.loads(args.input.read_text(encoding="utf-8")), args.timezone_offset,
            )
            with args.output.open("x", encoding="utf-8") as output:
                output.write(json.dumps(result, indent=2, allow_nan=False) + "\n")
            print(args.output)
    except (OSError, ValueError, KeyError, RuntimeError, subprocess.SubprocessError) as error:
        print(f"ERROR: {error}", file=sys.stderr)
        if isinstance(error, subprocess.CalledProcessError) and error.stderr:
            print(error.stderr, file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
