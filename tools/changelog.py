#!/usr/bin/env python3
"""Combines the changelog files of changelog.d into CHANGELOG.md.

Each pull request writes its changelog lines to a file of its own,
changelog.d/exporter/<name>.md or changelog.d/chart/<name>.md, so two pull
requests never edit the same lines (changelog.d/README.md). Run it from the
repository root:

    python3 tools/changelog.py check
    python3 tools/changelog.py release exporter 1.9.0
    python3 tools/changelog.py release chart 1.9.0
    python3 tools/changelog.py combined exporter

check refuses a file that a release could not combine. release writes the
component's files, in the order of their names, into CHANGELOG.md as the
section `## exporter 1.9.0`, and deletes them. When CHANGELOG.md's newest
section of the component is that version already, their lines are added to it,
for a change merged after the release was prepared. A chart's section begins
with the exporter release that Chart.yaml's appVersion names, unless an
earlier chart deployed it. combined fails while a file of the component is
left: the release workflows run it, since such a change would ship without its
lines. It uses the standard library alone.
"""

import pathlib
import re
import sys

CHANGELOG = pathlib.Path("CHANGELOG.md")
FILES = pathlib.Path("changelog.d")
CHART = pathlib.Path("charts/prometheus-universal-exporter/Chart.yaml")
COMPONENTS = ("exporter", "chart")
CHANGED = "### What changed for you"
SUBSECTIONS = (CHANGED, "### New", "### Fixed")
NOTHING = "- Nothing; you can upgrade without changes."


def fail(message):
    sys.exit("changelog: " + message)


def files(component):
    """The component's changelog files, in the order of their names."""
    return sorted(path for path in (FILES / component).glob("*") if not path.name.startswith("."))


def split(lines):
    """The lines of each subsection, without blank lines around them."""
    out, name = {}, None
    for line in lines:
        if line.startswith("### "):
            name = line
            out[name] = []
        elif name is not None:
            out[name].append(line)
    return {name: "\n".join(body).strip("\n").splitlines() for name, body in out.items()}


def problems(path):
    """What keeps a changelog file from being combined."""
    if not path.is_file() or not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._-]*\.md", path.name):
        return ["%s: not a file named <name>.md, of letters, digits, dots, dashes and underscores" % path]
    out, at, items = [], -1, None
    for number, line in enumerate(path.read_text(encoding="utf-8").splitlines(), 1):
        where = "%s:%d: " % (path, number)
        if line.startswith("#"):
            if items == 0:
                out.append(where + "the subsection above has no line")
            if line not in SUBSECTIONS:
                out.append(where + "%r is not one of %s" % (line, ", ".join(SUBSECTIONS)))
            elif SUBSECTIONS.index(line) <= at:
                out.append(where + "%r is repeated or out of the order %s" % (line, ", ".join(SUBSECTIONS)))
            else:
                at = SUBSECTIONS.index(line)
            items = 0
        elif line.startswith("- ") and items is not None:
            items += 1
            if line.startswith("- Nothing"):
                out.append(where + "leave the subsection out when it has nothing to say; the release writes that line")
        elif line.strip() and (not items or not line.startswith("  ")):
            out.append(where + "%r is neither a line of a list (`- `) under a subsection nor indented under one" % line)
    if not items:
        out.append("%s: ends without a line under a subsection" % path)
    return out


def check():
    """Refuses every file that is misplaced or misshapen."""
    out = []
    for path in sorted(FILES.glob("*")):
        if path.name.startswith(".") or path.name == "README.md":
            continue
        if path.name not in COMPONENTS or not path.is_dir():
            out.append("%s: a changelog file belongs in %s" % (path, " or ".join("%s/%s/" % (FILES, name) for name in COMPONENTS)))
    for component in COMPONENTS:
        for path in files(component):
            out += problems(path)
    if out:
        fail("\n  ".join(["%s has files a release cannot combine (see %s/README.md):" % (FILES, FILES)] + out))


def deploys(text):
    """The chart's line on the exporter release it deploys, if it is new."""
    match = re.search(r'^appVersion: "?([0-9.]+)"?$', CHART.read_text(encoding="utf-8"), re.MULTILINE)
    if match is None:
        fail("%s has no appVersion" % CHART)
    start = "- Deploys exporter %s:" % match[1]
    if any(line.startswith(start) for line in text.splitlines()):
        return []
    return [start + " read its `%s` before" % CHANGED, "  upgrading."]


def release(component, version):
    """Moves the component's files into the version's section."""
    check()
    text = CHANGELOG.read_text(encoding="utf-8")
    sections = list(re.finditer(r"^## .*$", text, re.MULTILINE))
    if not sections:
        fail("%s has no section" % CHANGELOG)
    heading = "## %s %s" % (component, version)
    newest = next((index for index, match in enumerate(sections) if match[0].startswith("## %s " % component)), None)
    start = end = sections[0].start()
    combined = {name: [] for name in SUBSECTIONS}
    if newest is not None:
        previous = sections[newest][0].split()[-1]
        if previous == version:
            start = sections[newest].start()
            end = sections[newest + 1].start() if newest + 1 < len(sections) else len(text)
            for name, lines in split(text[start:end].splitlines()).items():
                if name not in combined:
                    fail("%r has the subsection %r" % (heading, name))
                combined[name] = [line for line in lines if line != NOTHING]
        elif [int(part) for part in version.split(".")] < [int(part) for part in previous.split(".")]:
            fail("%s is older than %s, the newest %s section of %s" % (version, previous, component, CHANGELOG))
    if component == "chart":
        combined[CHANGED] = deploys(text) + combined[CHANGED]
    taken = files(component)
    for path in taken:
        for name, lines in split(path.read_text(encoding="utf-8").splitlines()).items():
            combined[name] += lines
    combined[CHANGED] = combined[CHANGED] or [NOTHING]
    section = heading + "\n\n"
    for name, lines in combined.items():
        if lines:
            section += "%s\n\n%s\n\n" % (name, "\n".join(lines))
    text = (text[:start] + section + text[end:]).rstrip("\n") + "\n"
    CHANGELOG.write_text(text, encoding="utf-8")
    for path in taken:
        path.unlink()
    print("changelog: %s has %r, from %d files, now deleted" % (CHANGELOG, heading, len(taken)))


def combined(component):
    """Refuses a release that would leave files of the component behind."""
    left = files(component)
    if left:
        fail("%s not in %s; run python3 tools/changelog.py release %s <version> and commit what it changes (docs/RELEASING.md)"
             % (", ".join(map(str, left)), CHANGELOG, component))


def main(args):
    if args == ["check"]:
        check()
    elif len(args) == 3 and args[0] == "release" and args[1] in COMPONENTS and re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+", args[2]):
        release(args[1], args[2])
    elif len(args) == 2 and args[0] == "combined" and args[1] in COMPONENTS:
        combined(args[1])
    else:
        print("usage: changelog.py check | release exporter|chart MAJOR.MINOR.PATCH | combined exporter|chart", file=sys.stderr)
        sys.exit(2)


if __name__ == "__main__":
    main(sys.argv[1:])
