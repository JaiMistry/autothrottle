#!/usr/bin/env python3
"""The changelog's entry for a release, and whether anything shipped.

    release_notes.py changelog PREV TAG DATE [SUMMARY [SECURITY]]
        moves CHANGELOG.md's Unreleased entries under TAG, released on DATE;
        SECURITY lists the IDs of the vulnerabilities it closes, which the
        release finds by scanning PREV's image and its own
    release_notes.py section TAG
        prints TAG's entry, as the release's notes
    release_notes.py shipped PREV
        exits 0 if anything that ships changed since PREV
    release_notes.py level
        prints the smallest release the Unreleased entries allow: patch,
        minor or major

CHANGELOG.md follows Keep a Changelog: each change that people would
notice adds its line under Unreleased as it lands. A release moves those
lines under its version, with a summary above them if one is given.

What ships is the code, its modules, the Dockerfile and the CSS build.
Commits that only touch tests, CI or docs never make a release on their
own. If nothing was written under Unreleased, the release lists the
commits that shipped instead, sorted by their first word: Add under
Added, Fix under Fixed, the rest under Changed.

Dependencies are not a type of change: an update that matters to users
is written under its type like anything else. A release that only
updates dependencies lists them under Changed, with who updated each and
in which pull request (or commit). Every release lists the vulnerabilities
it closes under Security, one line each: the ID, linked
to its advisory, then the advisory's own summary and, after an arrow, the update
that closed it, found by matching the advisory's fixed version against what
changed since the last release. An update named there isn't listed
again under Changed.
A section with nothing in it is left out.

Semantic Versioning decides the level: Fixed and Security allow a patch,
Added, Changed and Deprecated need a minor release, and Removed, or an
entry marked **Breaking:**, a major one. Only what was written under
Unreleased counts: a change people would notice always writes its line
there, so commits without one are internal.
"""
import json
import os
import re
import subprocess
import sys
import urllib.request

REPO = os.environ.get("GITHUB_REPOSITORY", "JaiMistry/autothrottle")
CHANGELOG = "CHANGELOG.md"
DEP_FILES = {"go.mod", "go.sum", "package.json", "package-lock.json", "Dockerfile"}
IMAGE_NAMES = {"golang": "Go", "node": "Node.js (CSS build only)"}


def git(*args):
    return subprocess.run(["git", *args], check=True, capture_output=True, text=True).stdout


def show(ref, path):
    try:
        return git("show", f"{ref}:{path}")
    except subprocess.CalledProcessError:
        return ""


def ships(path):
    if path in DEP_FILES:
        return True
    if not path.startswith(("cmd/", "internal/")):
        return False
    return not path.endswith("_test.go") and "/testdata/" not in path


def commits(prev):
    out = git("log", "--no-merges", "--reverse", "--format=%H%x1f%an%x1f%s", f"{prev}..HEAD")
    for line in out.splitlines():
        sha, author, subject = line.split("\x1f")
        files = git("diff-tree", "--no-commit-id", "--name-only", "-r", sha).split()
        if any(ships(f) for f in files):
            yield sha, author, subject, files


def go_requires(ref, indirect=False):
    mods, block = {}, False
    for line in show(ref, "go.mod").splitlines():
        line = line.strip()
        if line.startswith("require ("):
            block = True
            continue
        if block and line == ")":
            block = False
            continue
        if "// indirect" in line and not indirect:
            continue
        parts = line.removeprefix("require ").split() if block or line.startswith("require ") else []
        if len(parts) >= 2:
            mods[parts[0]] = parts[1]
    return mods


def images(ref):
    found = {}
    dockerfile = show(ref, "Dockerfile")
    # FROM source builds on an earlier stage, and FROM scratch on nothing.
    stages = {"scratch", *re.findall(r"^FROM\s.*\sAS\s+(\S+)", dockerfile, re.M | re.I)}
    # Past any flags: FROM --platform=$BUILDPLATFORM golang:1.27-alpine.
    for m in re.finditer(r"^FROM\s+(?:--\S+\s+)*(\S+)", dockerfile, re.M):
        name, _, tag = m.group(1).partition(":")
        if name in stages:
            continue
        found[IMAGE_NAMES.get(name, name)] = re.sub(r"-(alpine|slim)$", "", tag) or "latest"
    return found


def npm_direct(ref):
    try:
        pkg = json.loads(show(ref, "package.json") or "{}")
        lock = json.loads(show(ref, "package-lock.json") or "{}")
    except json.JSONDecodeError:
        return {}
    names = {**pkg.get("dependencies", {}), **pkg.get("devDependencies", {})}
    return {n: lock.get("packages", {}).get(f"node_modules/{n}", {}).get("version", "") for n in names}


def version_changes(old_ref, new_ref):
    lines = []
    for read in (images, go_requires, npm_direct):
        old, new = read(old_ref), read(new_ref)
        for name in sorted(old.keys() | new.keys(), key=lambda n: (n not in IMAGE_NAMES.values(), n)):
            a, b = old.get(name), new.get(name)
            if a == b:
                continue
            if not a:
                lines.append(f"Add {name} {b}")
            elif not b:
                lines.append(f"Remove {name}")
            else:
                lines.append(f"Update {name} to {b}")
    return lines


ADVISORIES = {"GO": "https://pkg.go.dev/vuln/{}", "CVE": "https://nvd.nist.gov/vuln/detail/{}",
              "GHSA": "https://github.com/advisories/{}"}


def fetch_advisory(vuln):
    """The advisory in OSV form, or {} when it can't be had: a line then
    says less, never something made up."""
    url = (f"https://vuln.go.dev/ID/{vuln}.json" if vuln.startswith("GO-")
           else f"https://api.osv.dev/v1/vulns/{vuln}")
    try:
        with urllib.request.urlopen(url, timeout=15) as resp:
            return json.load(resp)
    except Exception as err:  # noqa: BLE001 (any failure means no details)
        print(f"Couldn't read the advisory for {vuln}: {err}", file=sys.stderr)
        return {}


def describe(summary):
    """An advisory's summary as the rest of a sentence: a plain capitalised
    first word lowercased (Excessive, not HTTPS or ReverseProxy), no full stop."""
    summary = " ".join((summary or "").split()).rstrip(".")
    first = summary.split(" ", 1)[0]
    if first[:1].isupper() and first[1:].islower():
        summary = summary[0].lower() + summary[1:]
    return summary


def parse_version(v):
    """1.27.5, v0.51.0 or go1.27.5 as a tuple to compare; None if not a version."""
    m = re.match(r"^(?:go|v)?(\d+(?:\.\d+)*)", v or "")
    return tuple(int(x) for x in m.group(1).split(".")) if m else None


def fixed_versions(osv):
    """{package: [versions that fix it]} from an advisory; Go's own library is "Go"."""
    out = {}
    for affected in osv.get("affected", []):
        name = affected.get("package", {}).get("name", "")
        if name in ("stdlib", "toolchain"):
            name = "Go"
        for r in affected.get("ranges", []):
            for event in r.get("events", []):
                if "fixed" in event:
                    out.setdefault(name, []).append(event["fixed"])
    return out


def dependency_updates(prev):
    """Each version change since PREV as (name, old, new, sha, author, subject)."""
    found = []
    for sha, author, subject, files in commits(prev):
        if not any(f in DEP_FILES for f in files):
            continue
        # Indirect modules too: a vulnerability can be in one.
        for read in (images, lambda ref: go_requires(ref, indirect=True), npm_direct):
            old, new = read(f"{sha}^"), read(sha)
            for name in new:
                if old.get(name) and old[name] != new[name]:
                    found.append((name, old[name], new[name], sha, author, subject))
    return found


def closing_update(osv, updates):
    """The update that raised a package to a version fixing the advisory,
    from below that version to it or past it. A fix listed for another
    release line (1.26.12 beside 1.27.5) is never between the two."""
    fixes = fixed_versions(osv)
    for name, old, new, *rest in reversed(updates):
        a, b = parse_version(old), parse_version(new)
        if not a or not b or name not in fixes:
            continue
        for f in map(parse_version, fixes[name]):
            if f and a < f <= b:
                return (name, old, new, *rest)
    return None


def reference(sha, subject, refs):
    """([#36]) for a pull request, ([e47ea62]) for a commit, its link added to refs."""
    pr = re.search(r"\(#(\d+)\)$", subject)
    if pr:
        label, url = f"#{pr.group(1)}", f"https://github.com/{REPO}/pull/{pr.group(1)}"
    else:
        label, url = sha[:7], f"https://github.com/{REPO}/commit/{sha}"
    refs[label] = url
    return f"([{label}])"


def distinct(vulns, osvs):
    """One ID per vulnerability, in the order given. Scanners name the same
    one differently (govulncheck GO-2026-7052, Trivy its CVE), and an
    advisory lists its other names as aliases: Go's own ID is kept over
    GitHub's, and either over the CVE."""
    rank = {"GO": 0, "GHSA": 1, "CVE": 2}
    names = {v: {v, *osvs[v].get("aliases", [])} for v in vulns}
    kept = []
    for vuln in sorted(vulns, key=lambda v: rank[v.split("-")[0]]):
        if not any(names[vuln] & names[k] for k in kept):
            kept.append(vuln)
    return [v for v in vulns if v in kept]


def advisories(ids, prev, refs, fetch=fetch_advisory):
    """Security lines for the vulnerabilities a release closes, and the
    updates they name as (name, new), for Changed to leave out."""
    lines, named = [], set()
    vulns = list(dict.fromkeys(re.findall(r"(?:GO|CVE|GHSA)-[\w-]+", ids)))
    updates = dependency_updates(prev) if prev and vulns else []
    osvs = {vuln: fetch(vuln) for vuln in vulns}
    for vuln in distinct(vulns, osvs):
        refs[vuln] = ADVISORIES[vuln.split("-")[0]].format(vuln)
        osv = osvs[vuln]
        line = f"- [{vuln}]"
        summary = describe(osv.get("summary", ""))
        if summary:
            line += f": {summary}"
        update = closing_update(osv, updates)
        if update:
            name, _, new, sha, _, subject = update
            named.add((name, new))
            line += f" → closed by updating {name} to {new}. {reference(sha, subject, refs)}"
        else:
            line += " → closed in this release."
        lines.append(line)
    return lines, named


def person(name):
    """@name as a link: GitHub links mentions on a release page, but not in a file."""
    url = f"https://github.com/apps/{name.removesuffix('[bot]')}" if name.endswith("[bot]") else f"https://github.com/{name}"
    return f"[@{name}]({url})"


def credit(sha, author, subject, refs):
    """by @author (#12), or (the commit) when it didn't come from a pull
    request. Either is a reference, its link added to refs."""
    return f"by {person(author)} {reference(sha, subject, refs)}"


def linkify(text):
    """A bare #12 or @name written in an entry, as a link: #12 as a reference,
    defined at the bottom of the file. Ones already linked are left alone."""
    text = re.sub(r"(?<![\w\[/#])#(\d+)\b", r"[#\1]", text)
    return re.sub(r"(?<![\w\[/.@])@([A-Za-z0-9-]+(?:\[bot\])?)(?![\w\]])", lambda m: person(m.group(1)), text)


def compare(prev, tag):
    return f"https://github.com/{REPO}/compare/{prev}...{tag}" if prev else f"https://github.com/{REPO}/releases/tag/{tag}"


def generated(prev, refs):
    """Added, Changed, Fixed from the commits, and the dependency updates,
    as {title: [lines]}."""
    sections = {"Added": [], "Changed": [], "Fixed": [], "Dependencies": []}
    for sha, author, subject, files in commits(prev):
        word = subject.split()[0]
        update = author.startswith("renovate") or (word in ("Update", "Bump") and all(f in DEP_FILES for f in files if ships(f)))
        if any(f in DEP_FILES for f in files):
            changes = version_changes(f"{sha}^", sha)
            if not changes and update:
                # Something the comparison doesn't read, such as a package
                # only the CSS build's tools use.
                changes = [re.sub(r"\s*\(#\d+\)$", "", subject)]
            sections["Dependencies"] += [f"{c} {credit(sha, author, subject, refs)}" for c in changes]
        if update:
            continue
        sections["Added" if word == "Add" else "Fixed" if word == "Fix" else "Changed"].append(subject)
    return sections


LEVELS = ("patch", "minor", "major")
SECTION_LEVEL = {"Fixed": "patch", "Security": "patch", "Added": "minor", "Changed": "minor",
                 "Deprecated": "minor", "Removed": "major"}


def level(unreleased):
    """The smallest release the Unreleased entries allow."""
    need = "patch"
    found = [SECTION_LEVEL.get(h.strip(), "minor") for h in re.findall(r"^### (.+)$", unreleased, re.M)]
    if re.search(r"\*\*Breaking:\*\*", unreleased):
        found.append("major")
    for lvl in found:
        if LEVELS.index(lvl) > LEVELS.index(need):
            need = lvl
    return need


def unnamed(dependency_lines, named):
    """The dependency lines less those a Security line names as what closed it."""
    return [d for d in dependency_lines if not any(d.startswith(f"Update {n} to {v} ") for n, v in named)]


def split(text):
    """The changelog as (head, unreleased body, the rest), the rest starting at the first release."""
    m = re.search(r"^## \[Unreleased\][^\n]*\n", text, re.M)
    if not m:
        sys.exit(f"{CHANGELOG} has no ## [Unreleased] heading")
    nxt = re.search(r"^## \[|^\[[^\]]+\]: ", text[m.end():], re.M)
    end = m.end() + (nxt.start() if nxt else len(text) - m.end())
    return text[:m.end()], text[m.end():end].strip(), text[end:]


def changelog(prev, tag, date, summary="", security=""):
    with open(CHANGELOG) as f:
        head, unreleased, rest = split(f.read())
    version = tag.removeprefix("v")
    if re.search(rf"^## \[{re.escape(version)}\]", rest, re.M):
        sys.exit(f"{CHANGELOG} already has {version}")

    refs = {}
    found = generated(prev, refs) if prev else {}
    fixes, named = advisories(security, prev, refs)
    body = [linkify(summary.strip()), ""] if summary.strip() else []
    if unreleased:
        body += [linkify(unreleased), ""]
    elif not prev:
        body += ["Initial release.", ""]
    else:
        print(f"Nothing was written under Unreleased; listing the commits that shipped since {prev}.", file=sys.stderr)
        # Dependency updates are listed only in a release that has nothing
        # else: then they are what changed.
        if not any(found[t] for t in ("Added", "Changed", "Fixed")):
            found["Changed"] = unnamed(found["Dependencies"], named)
        for title in ("Added", "Changed", "Fixed"):
            if found[title]:
                body += [f"### {title}", "", *[f"- {i}" for i in found[title]], ""]
    if fixes:
        # Security is the last type, so fixes join a Security section
        # written by hand when it ends the entry.
        headings = re.findall(r"^### (.+?)\s*$", unreleased, re.M)
        if headings and headings[-1] == "Security":
            body[-2] = body[-2].rstrip() + "\n" + "\n".join(fixes)
        else:
            body += ["### Security", "", *fixes, ""]

    entry = f"## [{version}] - {date}\n\n" + "\n".join(body).strip() + "\n\n"
    links = re.sub(r"^\[Unreleased\]: .*$", f"[Unreleased]: {compare(tag, 'HEAD')}", rest, count=1, flags=re.M)
    links = re.sub(r"^(\[Unreleased\]: .*\n)", rf"\g<1>[{version}]: {compare(prev, tag)}\n", links, count=1, flags=re.M)
    # Each #12 in the entry links to its issue, unless already defined.
    for n in re.findall(r"\[#(\d+)\](?![(:])", entry):
        refs.setdefault(f"#{n}", f"https://github.com/{REPO}/issues/{n}")
    # Only those the entry uses: credits are made for updates it leaves out.
    missing = [f"[{k}]: {v}\n" for k, v in refs.items()
               if f"[{k}]" in entry and not re.search(rf"^\[{re.escape(k)}\]: ", links, re.M)]
    if missing:
        links = links.rstrip("\n") + "\n" + "".join(missing)
    with open(CHANGELOG, "w") as f:
        f.write(head + "\n" + entry + links.lstrip("\n"))


def section(tag):
    """TAG's entry without its heading, and the comparison with the release before."""
    with open(CHANGELOG) as f:
        text = f.read()
    version = tag.removeprefix("v")
    m = re.search(rf"^## \[{re.escape(version)}\][^\n]*\n(.*?)(?=^## \[|^\[[^\]]+\]: |\Z)", text, re.M | re.S)
    if not m:
        sys.exit(f"{CHANGELOG} has no entry for {version}")
    link = re.search(rf"^\[{re.escape(version)}\]: (\S+)", text, re.M)
    body = m.group(1).strip()
    out = body + "\n"
    if link and "/compare/" in link.group(1):
        out += f"\n**Full Changelog**: {link.group(1)}\n"
    # The references it uses, defined at the bottom of the file, come along,
    # including one followed by a colon: a Security line leads with its ID.
    used = dict.fromkeys(re.findall(r"\[([^\[\]]+)\](?![(\[])", body))
    defs = [d.group(0) for label in used if (d := re.search(rf"^\[{re.escape(label)}\]: \S+$", text, re.M))]
    if defs:
        out += "\n" + "\n".join(defs) + "\n"
    return out


if __name__ == "__main__":
    cmd, args = sys.argv[1], sys.argv[2:]
    if cmd == "changelog":
        changelog(args[0], args[1], args[2], *args[3:5])
    elif cmd == "section":
        sys.stdout.write(section(args[0]))
    elif cmd == "level":
        with open(CHANGELOG) as f:
            print(level(split(f.read())[1]))
    elif cmd == "shipped":
        sys.exit(0 if next(commits(args[0]), None) else 1)
    else:
        sys.exit(f"unknown command: {cmd}")
