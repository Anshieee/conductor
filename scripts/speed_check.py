# SPDX-License-Identifier: Apache-2.0
# Copyright 2026 the Conductor Authors and RockSolid Labs, Inc.
"""No change makes a Chat, a Terminal or Your turn slower to use.

    make speed-check
    python3 scripts/speed_check.py [--base BIN] [--head BIN]

Builds this tree's conductor and that of its merge base with origin/main, then
opens Needs you, a Chat and a Terminal on both with thirty sessions running,
and types in each (web/e2e/speed.spec.ts). The two are measured in turns, in
one run on one machine: nothing is compared with a stored time.

Exit 0 when it holds, 1 when an opening or a key is slower than on the merge
base, 2 when it could not tell: the machine was too busy, or something did not
build or open. 2 is not a pass.

The merge base's binary is kept under the git common directory, in
speed-check/<commit>/; delete that folder at any time. --base and --head take
a binary in place of a build.
"""

import argparse
import json
import os
import pathlib
import shutil
import statistics
import subprocess
import sys
import tempfile

ROOT = pathlib.Path(__file__).resolve().parent.parent
THRESHOLD = 1.25  # the median ratio, head to base, an act passes to be slower
FLOOR = 16.0  # and the median difference it passes too, in ms: one frame

HOLDS, SLOWER, UNSURE = "holds", "slower", "could not tell"


def passes(ratio, difference):
    return ratio > THRESHOLD and difference > FLOOR


def judge(rounds):
    """Each place and act of the rounds, with its figures and its answer.

    rounds: [{side: {place: {act: {"ms": n, <count>: n}}}}], side base or head, each round's two sides measured one after the other.
    """
    rows = []
    for place, acts in rounds[0]["base"].items():
        for act in acts:
            base, head = ([r[side][place][act] for r in rounds] for side in ("base", "head"))
            b, h = [x["ms"] for x in base], [x["ms"] for x in head]
            ratio = statistics.median(y / x for x, y in zip(b, h))
            difference = statistics.median(y - x for x, y in zip(b, h))
            # The base against itself, a round beside the next: what this run calls different with nothing changed.
            halves = list(zip(b[0::2], b[1::2]))
            noise = statistics.median(y / x for x, y in halves)
            apart = statistics.median(y - x for x, y in halves)
            noisy = passes(noise, apart) or passes(1 / noise, -apart)
            counts = {k: tuple(statistics.median(x[k] for x in side) for side in (base, head)) for k in base[0] if k != "ms"}
            rows.append({
                "place": place, "act": act, "base": statistics.median(b), "head": statistics.median(h), "ratio": ratio, "noise": noise,
                "counts": counts, "answer": UNSURE if noisy else SLOWER if passes(ratio, difference) else HOLDS,
            })
    return rows


def agree(first, second):
    """Two measures' answers by place and act: where they differ, it could not tell."""
    again = {(r["place"], r["act"]): r["answer"] for r in second}
    return {(r["place"], r["act"]): r["answer"] if r["answer"] == again[r["place"], r["act"]] else UNSURE for r in first}


def verdict(answers):
    return next((a for a in (SLOWER, UNSURE) if a in answers), HOLDS)


def check(measure, show=lambda rows: None):
    """The answer of a measure, taken once more before it says slower."""
    rows = judge(measure())
    show(rows)
    answers = {(r["place"], r["act"]): r["answer"] for r in rows}
    if SLOWER in answers.values():
        print("slower: measured once more, to be sure", flush=True)
        again = judge(measure())
        show(again)
        answers = agree(rows, again)
    for (place, act), answer in answers.items():
        if answer != HOLDS:
            print(f"{place}, {act}: {answer}")
    return verdict(answers.values())


def table(rows):
    lines = [f"{'place':<10} {'act':<5} {'base ms':>8} {'head ms':>8} {'ratio':>6} {'noise':>6}  {'answer':<15} counts, base > head"]
    for r in rows:
        counts = ", ".join(f"{k} {b:g} > {h:g}" for k, (b, h) in r["counts"].items())
        lines.append(f"{r['place']:<10} {r['act']:<5} {r['base']:>8.1f} {r['head']:>8.1f} {r['ratio']:>6.2f} {r['noise']:>6.2f}  {r['answer']:<15} {counts}")
    return "\n".join(lines)


def git(*args):
    return subprocess.run(["git", "-C", str(ROOT), *args], check=True, capture_output=True, text=True).stdout.strip()


def link(src, dst):
    try:
        os.link(src, dst)
    except OSError:  # another file system
        shutil.copy2(src, dst)


def build(tree, *options):
    # No commit stamped by go: a checkout made by git archive has none to read. make gives the version.
    env = {**os.environ, "GOFLAGS": (os.environ.get("GOFLAGS", "") + " -buildvcs=false").strip()}
    done = subprocess.run(["make", "web-build", "build-go", *options], cwd=tree, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    if done.returncode:
        raise RuntimeError(f"{tree} does not build:\n" + "\n".join(done.stdout.splitlines()[-30:]))


def base_binary():
    """The merge base's binary, built from a checkout of its own that is then removed, unless it is kept already."""
    commit = git("merge-base", "HEAD", "origin/main")
    kept = pathlib.Path(git("rev-parse", "--path-format=absolute", "--git-common-dir")) / "speed-check" / commit / "conductor"
    print(f"base: {commit[:12]}, {'kept from an earlier run' if kept.exists() else 'to build'}", flush=True)
    if kept.exists():
        return kept
    with tempfile.TemporaryDirectory(prefix="conductor-speed-") as tmp:
        tree = pathlib.Path(tmp) / "tree"
        tree.mkdir()
        tar = pathlib.Path(tmp) / "tree.tar"
        git("archive", "-o", str(tar), commit)
        subprocess.run(["tar", "-xf", str(tar), "-C", str(tree)], check=True)
        options = []
        lock, modules = "web/package-lock.json", "web/node_modules"
        if (tree / lock).read_bytes() == (ROOT / lock).read_bytes():
            # The packages this tree has installed: linked, as a build finds them only in its own folder. -o: not installed again.
            shutil.copytree(ROOT / modules, tree / modules, symlinks=True, copy_function=link, ignore=shutil.ignore_patterns(".cache"))
            options = ["-o", modules + "/.package-lock.json"]
            # And the fonts its build fetched, so that both builds have the same ones whatever the network does.
            fonts = modules + "/.cache/nuxt/fonts"
            if (ROOT / fonts).is_dir():
                shutil.copytree(ROOT / fonts, tree / fonts)
        build(tree, *options)
        kept.parent.mkdir(parents=True, exist_ok=True)
        part = kept.with_name(f"conductor.{os.getpid()}")
        shutil.copy2(tree / "bin/conductor", part)
        part.replace(kept)  # whole or not there
    return kept


def measured(base, head):
    """One run of the spec: its rounds."""
    with tempfile.TemporaryDirectory(prefix="conductor-speed-") as tmp:
        out = pathlib.Path(tmp) / "speed.json"
        env = {**os.environ, "CONDUCTOR_E2E_BIN": str(head), "CONDUCTOR_SPEED_BASE": str(base), "CONDUCTOR_SPEED_HEAD": str(head), "CONDUCTOR_SPEED_OUT": str(out)}
        print("load average before: %.0f, %.0f, %.0f on %d cores" % (*os.getloadavg(), os.cpu_count()), flush=True)
        subprocess.run(["npx", "playwright", "test", "e2e/speed.spec.ts"], cwd=ROOT / "web", env=env, check=True)
        print("load average after: %.0f, %.0f, %.0f" % os.getloadavg(), flush=True)
        return json.loads(out.read_text())


def main():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--base", type=pathlib.Path, help="a binary in place of the merge base's build")
    parser.add_argument("--head", type=pathlib.Path, help="a binary in place of this tree's build")
    args = parser.parse_args()
    try:
        if not args.head:
            print("head: this tree, to build", flush=True)
            build(ROOT)
        head = (args.head or ROOT / "bin/conductor").resolve(strict=True)
        base = args.base.resolve(strict=True) if args.base else base_binary()
        answer = check(lambda: measured(base, head), lambda rows: print(table(rows), flush=True))
    except Exception as e:  # whatever it is, never exit 1, which says slower
        print(f"speed check: {UNSURE}, nothing was judged: {type(e).__name__}: {e}", file=sys.stderr)
        return 2
    print(f"speed check: {answer}" + (" (not a pass: run it again when the machine is quieter)" if answer == UNSURE else ""))
    return {HOLDS: 0, SLOWER: 1, UNSURE: 2}[answer]


if __name__ == "__main__":
    sys.exit(main())
