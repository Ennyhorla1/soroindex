#!/usr/bin/env python3
"""Write each systemd unit documented in a Markdown file to a directory.

A unit is the first ```ini block after a heading such as
"### sep47idx-sync.service"; the heading is the file name. CI runs
`systemd-analyze verify` over the result, so the docs cannot drift from
what systemd accepts.

usage: extract-systemd-units.py DOC.md OUTDIR
"""
import pathlib
import re
import sys

HEADING = re.compile(r"^#{2,4} (\S+\.(?:service|socket|timer))\s*$")


def units(text):
    name, body, inside = None, [], False
    for line in text.splitlines():
        if inside:
            if line.startswith("```"):
                yield name, "\n".join(body) + "\n"
                name, body, inside = None, [], False
            else:
                body.append(line)
        elif HEADING.match(line):
            name = HEADING.match(line).group(1)
        elif name and line.strip() == "```ini":
            inside = True


def main(argv):
    if len(argv) != 3:
        sys.exit(__doc__)
    out = pathlib.Path(argv[2])
    out.mkdir(parents=True, exist_ok=True)
    found = list(units(pathlib.Path(argv[1]).read_text()))
    if not found:
        sys.exit("no systemd units found in " + argv[1])
    for name, body in found:
        (out / name).write_text(body)
        print(out / name)


if __name__ == "__main__":
    main(sys.argv)
