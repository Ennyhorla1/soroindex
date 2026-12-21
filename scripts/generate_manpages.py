#!/usr/bin/env python3
"""Generate one section-1 man page per command from the CLI's own flag help."""
import argparse
import os
import pathlib
import re
import subprocess
import tempfile


ROOT = pathlib.Path(__file__).resolve().parent.parent


def roff_text(value):
    value = value.replace("\\", r"\e").replace("\t", "    ")
    if value.startswith((".", "'")):
        value = r"\&" + value
    return value


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--out", type=pathlib.Path, default=ROOT / "man")
    args = parser.parse_args()

    env = {key: value for key, value in os.environ.items() if not key.startswith("SEP47IDX_")}
    with tempfile.TemporaryDirectory(prefix="sep47idx-man-") as tmp:
        binary = pathlib.Path(tmp) / "sep47idx"
        subprocess.run(["go", "build", "-o", str(binary), "./cmd/sep47idx"], cwd=ROOT, env=env, check=True)
        listing = subprocess.run([str(binary), "help"], cwd=ROOT, env=env, text=True, capture_output=True, check=True).stdout
        commands = re.findall(r"^  ([a-z0-9-]+)\s+(.+)$", listing, re.MULTILINE)
        if not commands:
            raise SystemExit("CLI help listed no commands")

        args.out.mkdir(parents=True, exist_ok=True)
        expected = set()
        for name, summary in commands:
            result = subprocess.run([str(binary), name, "-h"], cwd=ROOT, env=env, text=True, capture_output=True)
            if result.returncode != 0:
                raise SystemExit(f"{name} help exited {result.returncode}: {result.stderr}")
            help_text = result.stderr or result.stdout
            if not help_text.startswith(f"Usage of {name}:"):
                raise SystemExit(f"{name} did not expose its flag definitions through -h")

            page = [
                f'.TH "SEP47IDX-{name}" "1"',
                ".SH NAME",
                f"sep47idx-{name} \\- {roff_text(summary)}",
                ".SH SYNOPSIS",
                f".B sep47idx {name}",
                ".RI [ options ]",
                ".SH DESCRIPTION",
                roff_text(summary),
                ".SH OPTIONS",
                ".nf",
                *(roff_text(line) for line in help_text.rstrip().splitlines()),
                ".fi",
                "",
            ]
            path = args.out / f"sep47idx-{name}.1"
            path.write_text("\n".join(page), encoding="utf-8")
            expected.add(path.name)

        for stale in args.out.glob("sep47idx-*.1"):
            if stale.name not in expected:
                stale.unlink()
        print(f"Generated {len(expected)} man pages in {args.out}")


if __name__ == "__main__":
    main()
