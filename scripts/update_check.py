# SPDX-License-Identifier: Apache-2.0
# Copyright 2026 the Conductor Authors and RockSolid Labs, Inc.
"""What a person has stored, across an update, the way back, and the update again.

    python3 scripts/update_check.py [bin/conductor] [--published FILE]

The server of the newest published release, taken out of its Linux package
(downloaded, or FILE, a server of a release), and the one given sit in turn
over one data folder: the published, this, the published, this. Nobody runs
anything in between. At each sitting:

  - the server starts, and says of nothing stored that it cannot read it;
  - every page says what it said at the end of the last sitting, but for what
    this server does not know;
  - each kind of thing is changed and made: a project, tickets, a label, a
    comment, every saved agent, one of the person's own, a crew, its run, a
    session, the screens' layout; and nothing else changes with it.

Here the person also makes what the published release does not know, and at
the last sitting all of it must be there again.

A field, a file or a table this build stores in a way the published release
stumbles over fails here (AGENTS.md), and so does one it loses. Something new
that is stored gets its line in Sitting.make or make_ours. What a step the
published release does not have wrote for itself (the planner's request to
Brakeman) is not among them: it is not shown there, and stays.

Linux on x86-64 alone, as the package is. Exit 0 when all of it holds, 1 with
what does not, 2 when the published release could not be fetched or run.
"""

import argparse
import json
import os
import pathlib
import re
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request
import uuid

RELEASES = "https://api.github.com/repos/rocksolidlabs/conductor/releases?per_page=50"
PACKAGE = "_amd64.deb"  # the asset's name ends so
SERVER = "opt/Conductor/resources/conductor"  # in the package
TOKEN = "update-check-" + uuid.uuid4().hex

# A server's log line that says something stored did not read, or is not written.
COMPLAINT = re.compile(r"level=ERROR|unknown field|read-only|(cannot|could not|does not|did not) (be )?(read|parse|decode)|newer Conductor|unreadable|left out")

# The agent both members of a crew run: it does its task by itself (no prompt is read) and stays.
ROBOT = """
import os, subprocess, sys, time
def conductor(*args):
    return subprocess.run([os.environ.get("CONDUCTOR_BIN", "conductor"), "task", *args], capture_output=True, text=True)
if os.environ.get("CONDUCTOR_TASK"):
    task = conductor("context").stdout
    review = "Do not commit" in task
    if not review:
        with open("made-%s.txt" % os.environ["CONDUCTOR_TASK"], "w") as f:
            f.write("made\\n")
        subprocess.run(["git", "add", "-A", "--", "."], check=True)
        subprocess.run(["git", "-c", "user.name=Robot", "-c", "user.email=robot@example.com", "commit", "-q", "-m", "Made"], check=True)
    result = ["--summary", "made it"]
    if review:
        result = ["--verdict", "approved", "--summary", "it holds"]
        if "done line" in task:
            result += ["--line", "1:met tried it", "--line", "2:met tried it too"]
    for _ in range(60):
        said = conductor("result", *result)
        print(said.stdout + said.stderr, flush=True)
        if said.returncode == 0:
            break
        time.sleep(1)
for line in sys.stdin:
    pass
"""


class Failed(Exception):
    """Something a person stored is not there, or cannot be changed."""


def newest(releases):
    """The newest published release with a Linux package: its tag and the package's address."""
    out = [r for r in releases if not r["draft"] and any(a["name"].endswith(PACKAGE) for a in r["assets"])]
    if not out:
        raise RuntimeError("no published release has a Linux package")
    r = max(out, key=lambda r: r["published_at"])
    return r["tag_name"], next(a["url"] for a in r["assets"] if a["name"].endswith(PACKAGE))


def fetch(directory):
    """The newest published release's server, taken out of its package into directory."""
    headers = {"User-Agent": "conductor-update-check"}
    if os.environ.get("GITHUB_TOKEN"):
        headers["Authorization"] = "Bearer " + os.environ["GITHUB_TOKEN"]

    def get(url, accept, to):
        for left in (2, 1, 0):  # the network may fail once
            try:
                request = urllib.request.Request(url, headers={**headers, "Accept": accept})
                with urllib.request.urlopen(request, timeout=120) as r, open(to, "wb") as f:
                    shutil.copyfileobj(r, f)
                return to
            except OSError as e:
                if not left:
                    raise
                print(f"{url}: {e}; again", flush=True)
                time.sleep(5)

    tag, url = newest(json.loads(get(RELEASES, "application/vnd.github+json", directory / "releases.json").read_text()))
    print(f"the newest published release is {tag}", flush=True)
    package = get(url, "application/octet-stream", directory / "published.deb")
    subprocess.run(["dpkg-deb", "-x", str(package), str(directory / "published")], check=True)
    package.unlink()
    return directory / "published" / SERVER


def pick(value, path):
    """The member of a JSON value at a dotted path, None when there is none."""
    for part in path.split("."):
        if isinstance(value, list) and part.isdigit() and int(part) < len(value):
            value = value[int(part)]
        elif isinstance(value, dict):
            value = value.get(part)
        else:
            return None
    return value


def members(value, at=""):
    """Every member of every object in a JSON value, by where it is."""
    if isinstance(value, dict):
        return {f"{at}.{k}" for k in value}.union(*(members(v, f"{at}.{k}") for k, v in value.items()))
    return set().union(*(members(v, at + "[]") for v in value)) if isinstance(value, list) else set()


def name(entry):
    """What tells an entry of a list from the others, None for nothing."""
    return next((entry[k] for k in ("key", "id", "opId", "name") if entry.get(k)), None) if isinstance(entry, dict) else None


# What moves though nobody changed the thing it is of, by where a page has it: counts, times of change, and what a server makes
# of a run as it is now or of a plan's crew.
MOVES = re.compile(r"\.(rev|updatedAt|nextNumber|crewChanged)$|^\.(at|live|total|record)$|\.run\.record$|\.projects\[\w+\]\.open$|\.members\[\w+\]\.(status|diff)$|\.records\[\w+\]\.entries$")


def lost(was, now, moved=(), known=None, at=""):
    """What the JSON value was says and now does not. moved are the values a person has changed since; known, the members the
    server that says now ever shows: one it does not know is no loss, nor is an entry with one that is kept from it whole."""
    if isinstance(was, dict) and isinstance(now, dict):
        out = []
        for k, v in was.items():
            where = f"{at}.{k}"
            if MOVES.search(where) or known is not None and place(where) not in known:
                continue
            if k in now:
                out += lost(v, now[k], moved, known, where)
            elif v not in (None, "", [], {}, False, 0):  # what is empty may be left out
                out.append(f"{where} {json.dumps(v)[:120]}")
        return out
    if isinstance(was, list) and isinstance(now, list) and any(isinstance(v, (dict, list)) for v in was):
        out, left = [], list(now)
        for v in was:
            # The entry of its name or, for one with none, the one most like it that no other is taken for.
            who = name(v)
            tries = [(lost(v, w, moved, known, f"{at}[{who or ''}]"), i) for i, w in enumerate(left) if name(w) == who]
            gone, i = min(tries, key=lambda t: len(t[0]), default=([f"{at} {who or json.dumps(v)[:120]}"], None))
            if gone and not who and known is not None and not members(v, place(at) + "[]") <= known:
                continue
            if i is not None:
                del left[i]
            out += gone
        return out
    same = was == now and isinstance(was, bool) == isinstance(now, bool)
    return [] if same or any(was == m for m in moved if type(m) is type(was)) else [f"{at} was {json.dumps(was)[:120]}, is {json.dumps(now)[:120]}"]


def place(at):
    """Where a member is, whichever entries it is in."""
    return re.sub(r"\[[^\]]*\]", "[]", at)


class Sitting:
    """A server over the data folder, from its start to its stop, and a person at it."""

    def __init__(self, binary, where, ours):
        self.root, self.ours = where, ours
        with socket.socket() as s:
            s.bind(("127.0.0.1", 0))
            self.url = "http://127.0.0.1:%d" % s.getsockname()[1]
        env = {k: os.environ[k] for k in ("PATH", "LANG", "USER") if k in os.environ}
        env.update(HOME=str(where / "home"), SHELL="/bin/sh", CONDUCTOR_DATA_DIR=str(where / "data"), CONDUCTOR_WORKBENCH_TOKEN=TOKEN)
        env.update(CONDUCTOR_REACH="off", CONDUCTOR_RENDEZVOUS="0", CONDUCTOR_ALLOWED_ROOTS=str(where / "home"), CONDUCTOR_DEFAULT_CWD=str(where / "home" / "repo"))
        self.log = where / "server.log"
        with open(self.log, "wb") as out:
            argv = [str(binary), "serve", "--config", str(where / "conductor.json"), "--listen", self.url.removeprefix("http://")]
            self.process = subprocess.Popen(argv, env=env, stdin=subprocess.DEVNULL, stdout=out, stderr=out, start_new_session=True)
        try:
            self.wait("start", lambda: self.process.poll() is not None or self.answers())
            if self.process.poll() is not None:
                raise Failed("it does not start: " + self.log.read_text(errors="replace").strip().splitlines()[-1])
        except Failed:
            self.stop()
            raise

    def answers(self):
        try:
            return self.call("GET", "/api/health")[0] == 200
        except OSError:
            return False

    def stop(self):
        if self.process.poll() is None:
            self.process.send_signal(signal.SIGTERM)
            self.process.wait(60)

    def wait(self, what, met, seconds=120):
        until = time.monotonic() + seconds
        while not (got := met()):
            if time.monotonic() > until:
                raise Failed(f"it did not {what} within {seconds} s")
            time.sleep(0.2)
        return got

    def call(self, method, path, body=None):
        data = None if body is None else json.dumps(body).encode()
        request = urllib.request.Request(self.url + path, data, {"Authorization": "Bearer " + TOKEN, "Content-Type": "application/json"}, method=method)
        try:
            with urllib.request.urlopen(request, timeout=60) as r:
                text = r.read().decode()
                return r.status, json.loads(text) if text.strip() else {}
        except urllib.error.HTTPError as e:
            return e.code, e.read().decode(errors="replace").strip()

    def do(self, method, path, body=None):
        """A call a person's press makes, which must be taken."""
        status, reply = self.call(method, path, body)
        if status >= 300:
            raise Failed(f"{method} {path} is refused: {status} {reply}")
        return reply

    def op(self, path, **body):
        return self.do("POST", "/api/dispatch" + path, {"opId": uuid.uuid4().hex, **body})

    def pages(self):
        """Every page a person opens over what is stored: the replies by path."""
        out = {}

        def read(path):
            out[path] = self.do("GET", path)
            return out[path]

        for path in ("/api/dispatch/people", "/api/dispatch/views", "/api/history/sessions", "/api/ui/layout", "/api/ui/palette", "/api/ui/pins"):
            read(path)
        for agent in self.saved():
            read("/api/catalog/" + agent)
        for crew in read("/api/crews")["crews"]:
            read(f"/api/crews/{crew['id']}")
            for run in read(f"/api/crews/{crew['id']}/runs")["runs"]:
                read(f"/api/runs/{run['id']}")
        for project in read("/api/dispatch/projects")["projects"]:
            key = project.get("project", project)["key"]
            read(f"/api/dispatch/projects/{key}")
            for ticket in read(f"/api/dispatch/tickets?project={key}&limit=200")["tickets"]:
                at = f"/api/dispatch/tickets/{ticket['key']}"
                read(at)
                for part in ("comments", "history", "reviews"):
                    read(f"{at}/{part}")
                for plan in read(f"{at}/plans")["plans"]:
                    read(f"/api/dispatch/plans/{plan['id']}")
                for run in read(f"{at}/runs")["entries"]:
                    read(f"/api/runs/{run['run']['id']}")
        return out

    def saved(self):
        return [a["id"] for a in self.do("GET", "/api/catalog")["agents"] if a.get("source") == "saved"]

    def edit_agent(self, agent, **change):
        """The Agents page's save (agentPayload): every field it was given sent back, with the change, and an agent's way to run
        as a chat only here, for one that replaces no other."""
        got = self.do("GET", "/api/catalog/" + agent)["agent"]
        left_out = {"source", "replaces", "available", "version", "identity", "path", "opensChat"}
        if not self.ours or got["source"] != "saved" or got.get("replaces"):
            left_out.add("protocol")
        self.do("POST", "/api/catalog", {**{k: v for k, v in got.items() if k not in left_out}, **change})

    def ends(self, run):
        """The run, once it ended: a failure fails here."""
        got = self.wait("finish a run", lambda: (r := self.do("GET", "/api/runs/" + run)["run"]).get("outcome") and r)
        if got["outcome"] != "succeeded":
            raise Failed(f"the run {run} ended {got['outcome']}: {json.dumps(got.get('tasks'))[:2000]}")
        return run

    def make(self, tag, first):
        """What both releases know, made or changed: what each page must say of it."""
        said = {}
        if first:
            self.op("/projects", key="UP", name="Update", cwd=str(self.root / "home" / "repo"))
            self.op("/tickets", project="UP", title="First")
            self.do("POST", "/api/catalog", {"id": "mine", "name": "Mine", "command": ["cat"], "allowArgs": False})
        for agent in {"codex", *self.saved()}:
            self.edit_agent(agent, description=tag)
            said["/api/catalog/" + agent, "agent.description"] = tag
        self.op("/tickets/UP-1/edit", set={"title": tag})
        said["/api/dispatch/tickets/UP-1", "ticket.title"] = tag
        self.op("/tickets/UP-1/comments", body="From " + tag)
        self.op("/tickets", project="UP", title="Made in " + tag)
        self.op("/projects/UP/labels", name=tag, color="green")
        width = 0.4 + len(tag) / 100 + int(tag[-1]) / 1000
        self.do("PUT", "/api/ui/layout", {"v": 1, "editor": {"layout": "side", "split": width}})
        said["/api/ui/layout", "editor.split"] = width
        tasks = [{"id": "build", "member": "builder", "kind": "work", "instructions": "Make it."}, {"id": "check", "member": "checker", "kind": "review", "instructions": "Read it.", "needs": ["build"]}]
        crew = [{"name": n, "agentId": "robot", "prompt": "", "start": {"when": "task"}} for n in ("builder", "checker")]
        crew = self.do("POST", "/api/crews", {"name": "Crew " + tag, "goal": "make it", "cwd": str(self.root / "home" / "repo"), "where": "server", "isolation": "worktree", "members": crew, "tasks": tasks})
        self.ends(self.do("POST", f"/api/crews/{crew.get('crew', crew)['id']}/launch", {})["run"]["id"])
        session = self.do("POST", "/api/sessions", {"agentId": "shell", "name": "Shell " + tag, "cwd": str(self.root / "home" / "repo")})
        self.do("DELETE", "/api/sessions/" + session.get("session", session)["id"])
        return said

    def make_ours(self, tag):
        """What the published release does not know, for this build to find again after it."""
        self.edit_agent("mine", vendor="Me", prompt={"args": ["--ask", "{prompt}"]})
        # A built-in agent nobody saved before, and a copy of it: whole, as the page saves them, they hold all this build knows.
        self.edit_agent("claude", description=tag)
        self.do("POST", "/api/catalog/claude/clone", {"id": "claude-copy-" + tag[-1], "name": "A copy", "command": ["claude"], "allowArgs": True})
        ticket = self.op("/tickets", project="UP", title="Started in " + tag, acceptance="- It opens.\n- It says why not.")["ticket"]["key"]
        plan = self.op(f"/tickets/{ticket}/plans", ready={"builder": "robot", "checker": "robot"})["plan"]
        self.op(f"/plans/{plan['id']}/approve")
        run = self.ends(self.op(f"/tickets/{ticket}/launch", plan=plan["id"], start=True)["run"]["id"])
        return {("/api/catalog/mine", "agent.vendor"): "Me", ("/api/runs/" + run, "run.tasks.1.result.doneLines.1.how"): "tried it too"}


# What make gives a value of its own at each sitting: that value may be another at the next, wherever a page says it.
CHANGED = {"agent.description", "ticket.title", "editor.split"}


def compare(what, was, now, moved=(), known=None):
    """Failed, unless every page of was is among now and says what it said."""
    out = [f"no page {page}" for page in was if page not in now]
    out += [f"{page}: {x}" for page, v in was.items() if page in now for x in lost(v, now[page], moved, known)]
    if out:
        raise Failed(f"{what}, {len(out)} things are lost or changed:\n    " + "\n    ".join(out[:12]))


def sit(name, binary, where, state, ours):
    """One sitting: what is there, what is made, and what the log says of it."""
    print(name, flush=True)
    s = Sitting(binary, where, ours)
    try:
        start, moved = s.pages(), state["tags"]
        compare("since the last sitting", state["pages"], start, known=None if ours else state["known"])
        if ours and state["ours"]:
            compare("since this build's last sitting", state["ours"], start, moved)
        tag = "sitting %d" % state["n"]
        said = s.make(tag, not state["pages"])
        if ours:
            said.update(s.make_ours(tag))
        end = s.pages()
        for (page, path), want in said.items():
            if (got := pick(end.get(page), path)) != want:
                raise Failed(f"{page} says {path} is {got!r} once it was made {want!r}")
        if ours:  # what the published release loses of its own accord is found by the comparison with this build's last sitting
            compare("with what was changed", start, end, moved)
        state.update(pages=end, tags=moved + [v for (page, path), v in said.items() if path in CHANGED], n=state["n"] + 1)
        state["ours" if ours else "known"] = end if ours else state["known"].union(*(members(v) for v in end.values()))
    finally:
        s.stop()
    if said := [line for line in s.log.read_text(errors="replace").splitlines() if COMPLAINT.search(line)]:
        raise Failed("its log says:\n    " + "\n    ".join(line[:400] for line in said[:8]))
    print(f"    {len(end)} pages, each kind of thing changed", flush=True)


def check(published, this, where):
    """The four sittings; Failed at the first thing that does not hold."""
    (where / "home" / "repo").mkdir(parents=True)
    git = ["git", "-C", str(where / "home" / "repo"), "-c", "user.name=Person", "-c", "user.email=person@example.com"]
    subprocess.run([*git, "init", "-q", "-b", "main"], check=True)
    subprocess.run([*git, "commit", "-q", "--allow-empty", "-m", "First"], check=True)
    (where / "robot.py").write_text(ROBOT)
    robot = {"id": "robot", "name": "Robot", "command": [sys.executable, str(where / "robot.py")], "allowArgs": True, "signal": {"kind": "none"}}
    (where / "conductor.json").write_text(json.dumps({"catalog": {"agents": [robot]}}))
    state = {"pages": {}, "ours": {}, "tags": [], "known": set(), "n": 1}
    for name, binary, ours in (("the published release", published, False), ("updated to this build", this, True), ("back on the published release", published, False), ("this build again", this, True)):
        try:
            sit(name, binary, where, state, ours)
        except Failed as e:
            raise Failed(f"{name}: {e}") from None


def main():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("this", nargs="?", default="bin/conductor", type=pathlib.Path)
    parser.add_argument("--published", type=pathlib.Path, help="a published release's server, in place of the newest one's")
    args = parser.parse_args()
    with tempfile.TemporaryDirectory(prefix="conductor-update-", ignore_cleanup_errors=True) as tmp:
        try:
            published = args.published or fetch(pathlib.Path(tmp))
            for binary in (published, args.this):
                print(subprocess.run([str(binary), "version"], capture_output=True, text=True, check=True).stdout.splitlines()[0], flush=True)
        except (OSError, RuntimeError, ValueError, subprocess.CalledProcessError) as e:
            print(f"update_check: the two servers are not both here to run: {e}", file=sys.stderr)
            return 2
        try:
            check(published.resolve(), args.this.resolve(), pathlib.Path(tmp) / "sittings")
        except Failed as e:
            print(f"FAILED  {e}", file=sys.stderr)
            return 1
    print("a person can update, go back and update again, and keeps everything")
    return 0


if __name__ == "__main__":
    sys.exit(main())
