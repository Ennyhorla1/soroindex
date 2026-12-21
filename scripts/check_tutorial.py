#!/usr/bin/env python3
"""Rerun the offline steps of a docs page and fail on any change.

A step is checked when its fenced ```text block directly follows the line
``<!-- tutorial: offline -->``. In such a block every line starting with
``$ `` is a command (a trailing backslash continues it on the next line) and
the lines up to the next command are its expected standard output. Standard
error is not compared; it is printed when a step fails. A command ending in
``&`` starts a background server: the checker waits until the port given by
its ``-addr``/``--addr 127.0.0.1:PORT`` flag accepts connections, and stops it
when the run ends.

Commands run with bash in a fresh temporary directory that holds only a
``testdata`` link to the repository's, so relative paths in the tutorial
resolve and nothing is written to the checkout. ``sep47idx`` and
``tutorialrpc`` are built from the checkout and put first on PATH, and every
``SEP47IDX_*`` variable is removed, so the steps use no network.

    scripts/check_tutorial.py            # check docs/tutorial_sep41.md; exit 1 on any difference
    scripts/check_tutorial.py --update   # rewrite the outputs from this run
    scripts/check_tutorial.py docs/cookbook.md   # check another page the same way

Blocks without the marker (steps that need testnet) are left alone.
"""

from __future__ import annotations

import argparse
import difflib
import os
import re
import socket
import subprocess
import sys
import tempfile
import time
from dataclasses import dataclass, field
from pathlib import Path

MARKER = "<!-- tutorial: offline -->"
REPO = Path(__file__).resolve().parent.parent
TUTORIAL = REPO / "docs" / "tutorial_sep41.md"  # the default page
STEP_TIMEOUT = 120
PORT = re.compile(r"--?addr[ =]127\.0\.0\.1:(\d+)")


@dataclass
class Step:
    command: str
    expected: list[str] = field(default_factory=list)


@dataclass
class Block:
    start: int  # index of the first line inside the fence
    end: int  # index of the closing fence
    steps: list[Step]


def parse(lines: list[str], name: str = TUTORIAL.name) -> list[Block]:
    blocks: list[Block] = []
    i = 0
    while i < len(lines):
        if lines[i].strip() == MARKER:
            j = i + 1
            if j >= len(lines) or lines[j].strip() != "```text":
                raise SystemExit(f"{name}:{i + 1}: {MARKER} must be followed by a ```text block")
            k = j + 1
            while k < len(lines) and lines[k].strip() != "```":
                k += 1
            if k == len(lines):
                raise SystemExit(f"{name}:{j + 1}: unclosed block")
            blocks.append(Block(j + 1, k, steps_of(lines[j + 1 : k], j + 2)))
            i = k
        i += 1
    if not blocks:
        raise SystemExit(f"{name}: no {MARKER} blocks found")
    return blocks


def steps_of(body: list[str], first_line: int) -> list[Step]:
    steps: list[Step] = []
    n = 0
    while n < len(body):
        line = body[n]
        if line.startswith("$ "):
            cmd = line[2:]
            while cmd.endswith("\\") and n + 1 < len(body):
                n += 1
                cmd = cmd[:-1] + "\n" + body[n]
            steps.append(Step(cmd))
        elif not steps:
            raise SystemExit(f"{name}:{first_line + n}: output before any command")
        else:
            steps[-1].expected.append(line)
        n += 1
    return steps


def build(bindir: Path) -> None:
    for pkg in ("./cmd/sep47idx", "./scripts/tutorialrpc"):
        subprocess.run(["go", "build", "-o", str(bindir) + os.sep, pkg], cwd=REPO, check=True)


def wait_for_port(port: int, proc: subprocess.Popen) -> None:
    deadline = time.monotonic() + 20
    while time.monotonic() < deadline:
        if proc.poll() is not None:
            raise SystemExit(f"background command exited with {proc.returncode} before port {port} opened")
        with socket.socket() as s:
            if s.connect_ex(("127.0.0.1", port)) == 0:
                return
        time.sleep(0.1)
    raise SystemExit(f"port {port} did not open within 20s")


def run(blocks: list[Block], workdir: Path, env: dict[str, str]) -> tuple[list[list[list[str]]], list[str]]:
    background: list[subprocess.Popen] = []
    outputs: list[list[list[str]]] = []
    failures: list[str] = []
    try:
        for block in blocks:
            got_block = []
            for step in block.steps:
                cmd = step.command.rstrip()
                if cmd.endswith("&"):
                    proc = subprocess.Popen(["bash", "-c", "exec " + cmd[:-1]], cwd=workdir, env=env)
                    background.append(proc)
                    m = PORT.search(cmd)
                    if not m:
                        raise SystemExit(f"background step has no -addr 127.0.0.1:PORT flag: {cmd}")
                    wait_for_port(int(m.group(1)), proc)
                    got_block.append([])
                    continue
                res = subprocess.run(["bash", "-o", "pipefail", "-c", cmd], cwd=workdir, env=env,
                                     capture_output=True, text=True, timeout=STEP_TIMEOUT)
                got = res.stdout.splitlines()
                got_block.append(got)
                if got != step.expected:
                    diff = "\n".join(difflib.unified_diff(step.expected, got, "tutorial", "this run", lineterm=""))
                    failures.append(f"$ {cmd}\n(exit {res.returncode})\n{diff}\nstderr:\n{res.stderr}")
            outputs.append(got_block)
    finally:
        for proc in background:
            proc.terminate()
            try:
                proc.wait(timeout=10)
            except subprocess.TimeoutExpired:
                proc.kill()
    return outputs, failures


def rewrite(lines: list[str], blocks: list[Block], outputs: list[list[list[str]]]) -> list[str]:
    out = list(lines)
    for block, got_block in sorted(zip(blocks, outputs), key=lambda p: p[0].start, reverse=True):
        body = []
        for step, got in zip(block.steps, got_block):
            first, *rest = step.command.split("\n")
            body.append("$ " + first + ("\\" if rest else ""))
            for i, cont in enumerate(rest):
                body.append(cont + ("\\" if i < len(rest) - 1 else ""))
            body.extend(got)
        out[block.start : block.end] = body
    return out


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    ap.add_argument("--update", action="store_true", help="rewrite the page's outputs from this run")
    ap.add_argument("page", nargs="?", type=Path, default=TUTORIAL, help="docs page to check (default: %(default)s)")
    args = ap.parse_args()
    page = args.page.resolve()
    lines = page.read_text().split("\n")
    blocks = parse(lines, page.name)
    with tempfile.TemporaryDirectory(prefix="tutorial-") as tmp:
        tmpdir = Path(tmp)
        bindir, workdir = tmpdir / "bin", tmpdir / "work"
        bindir.mkdir()
        workdir.mkdir()
        (workdir / "testdata").symlink_to(REPO / "testdata")
        build(bindir)
        env = {k: v for k, v in os.environ.items() if not k.startswith("SEP47IDX_")}
        env["PATH"] = f"{bindir}{os.pathsep}{env.get('PATH', '')}"
        env["TZ"] = "UTC"
        outputs, failures = run(blocks, workdir, env)
    steps = sum(len(b.steps) for b in blocks)
    if args.update:
        page.write_text("\n".join(rewrite(lines, blocks, outputs)))
        print(f"rewrote {steps} offline steps in {page.relative_to(REPO)}")
        return 0
    if failures:
        print(f"{len(failures)} of {steps} offline steps in {page.relative_to(REPO)} changed:\n", file=sys.stderr)
        print("\n\n".join(failures), file=sys.stderr)
        print("\nIf the change is intended, run scripts/check_tutorial.py --update and review the diff.", file=sys.stderr)
        return 1
    print(f"ok: {steps} offline steps in {len(blocks)} blocks reproduce {page.relative_to(REPO)}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
