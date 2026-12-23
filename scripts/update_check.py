# SPDX-License-Identifier: Apache-2.0
# Copyright 2026 the Conductor Authors and RockSolid Labs, Inc.
"""What a person has stored, across an update, the way back, and the update again.

    python3 scripts/update_check.py [bin/conductor] [--published FILE]

The server of the newest published release, taken out of its Linux package
(downloaded, or FILE, a server of a release), and the one given sit in turn
over one data folder: the published, this, the published, this. Nobody runs
anything in between. At each sitting:

  - the server starts, and says of nothing stored that it cannot read it;
  - everything made before is there, as it was last changed;
  - it can be changed, and more be made: a project, tickets, a label, a
    comment, a saved agent, one of the person's own, a crew, its run, a
    session, the screens' layout; and here also what the published release
    does not know, which must be there again at the last sitting.

A field, a file or a table this build stores in a way the published release
stumbles over fails here (AGENTS.md, Stored data), and so does one it loses.
Something new that is stored gets its line in Sitting.make or make_ours.

Linux on x86-64 alone, as the package is. Exit 0 when all of it holds, 1 with
what does not, 2 when the published release could not be fetched or run.
"""

import argparse
import json
import os
import pathlib
import re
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

    def get(url, accept):
        return urllib.request.urlopen(urllib.request.Request(url, headers={**headers, "Accept": accept}), timeout=120)

    with get(RELEASES, "application/vnd.github+json") as r:
        tag, url = newest(json.load(r))
    print(f"the newest published release is {tag}", flush=True)
    package = directory / "published.deb"
    with get(url, "application/octet-stream") as r, open(package, "wb") as f:
        while chunk := r.read(1 << 20):
            f.write(chunk)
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


def entries(value, at=""):
    """Every entry of every list in a JSON value, by where the list is and the entry's key, id or name."""
    if isinstance(value, dict):
        return {e for k, v in value.items() for e in entries(v, f"{at}.{k}")}
    if not isinstance(value, list):
        return set()
    out = set()
    for v in value:
        out |= entries(v, at)
        name = next((v[k] for k in ("key", "id", "name") if v.get(k)), None) if isinstance(v, dict) else None
        if name:
            out.add((at, str(name)))
    return out


class Sitting:
    """A server over the data folder, from its start to its stop, and a person at it."""

    def __init__(self, binary, where):
        self.root = where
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

        for path in ("/api/catalog", "/api/dispatch/people", "/api/dispatch/views", "/api/history/sessions", "/api/ui/layout", "/api/ui/palette", "/api/ui/pins"):
            read(path)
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

    def ends(self, run):
        """The run, once it ended: a failure fails here."""
        got = self.wait("finish a run", lambda: (r := self.do("GET", "/api/runs/" + run)["run"]).get("outcome") and r)
        if got["outcome"] != "succeeded":
            raise Failed(f"the run {run} ended {got['outcome']}: {json.dumps(got.get('tasks'))[:2000]}")
        return run

    def make(self, tag, first):
        """What both releases know, made or changed: what each page must say from here on."""
        if first:
            self.op("/projects", key="UP", name="Update", cwd=str(self.root / "home" / "repo"))
            self.op("/tickets", project="UP", title="First")
        said = {}
        # The Agents page sends back every field it was given.
        for agent in ("claude", "mine"):
            got = {"id": "mine", "name": "Mine", "command": ["cat"], "allowArgs": False} if first and agent == "mine" else self.do("GET", "/api/catalog/" + agent)["agent"]
            view = ("source", "replaces", "available", "version", "identity", "path", "opensChat")
            self.do("POST", "/api/catalog", {**{k: v for k, v in got.items() if k not in view}, "description": tag})
            said["/api/catalog/" + agent, "agent.description"] = tag
        self.op("/tickets/UP-1/edit", set={"title": tag})
        said["/api/dispatch/tickets/UP-1", "ticket.title"] = tag
        self.op("/tickets/UP-1/comments", body="From " + tag)
        self.op("/tickets", project="UP", title="Made in " + tag)
        self.op("/projects/UP/labels", name=tag, color="green")
        self.do("PUT", "/api/ui/layout", {"v": 1, "editor": {"layout": "side", "split": (width := 0.4 if first else 0.6)}})
        said["/api/ui/layout", "editor.split"] = width
        tasks = [{"id": "build", "member": "builder", "kind": "work", "instructions": "Make it."}, {"id": "check", "member": "checker", "kind": "review", "instructions": "Read it.", "needs": ["build"]}]
        members = [{"name": n, "agentId": "robot", "prompt": "", "start": {"when": "task"}} for n in ("builder", "checker")]
        crew = self.do("POST", "/api/crews", {"name": "Crew " + tag, "goal": "make it", "cwd": str(self.root / "home" / "repo"), "where": "server", "isolation": "worktree", "members": members, "tasks": tasks})
        self.ends(self.do("POST", f"/api/crews/{crew.get('crew', crew)['id']}/launch", {})["run"]["id"])
        session = self.do("POST", "/api/sessions", {"agentId": "shell", "name": "Shell " + tag, "cwd": str(self.root / "home" / "repo")})
        self.do("DELETE", "/api/sessions/" + session.get("session", session)["id"])
        return said

    def make_ours(self, tag):
        """What the published release does not know, for this build to find again after it."""
        mine = self.do("GET", "/api/catalog/mine")["agent"]
        self.do("POST", "/api/catalog", {"id": "mine", "name": "Mine", "command": ["cat"], "allowArgs": False, "description": mine["description"], "vendor": "Me " + tag})
        ticket = self.op("/tickets", project="UP", title="Started in " + tag, acceptance="- It opens.\n- It says why not.")["ticket"]["key"]
        plan = self.op(f"/tickets/{ticket}/plans", ready={"builder": "robot", "checker": "robot"})["plan"]
        self.op(f"/plans/{plan['id']}/approve")
        run = self.ends(self.op(f"/tickets/{ticket}/launch", plan=plan["id"], start=True)["run"]["id"])
        return {("/api/catalog/mine", "agent.vendor"): "Me " + tag, ("/api/runs/" + run, "run.tasks.1.result.doneLines.1.how"): "tried it too"}


def sit(name, binary, where, state, ours):
    """One sitting: what is there, what is made, and what the log says of it."""
    print(name, flush=True)
    s = Sitting(binary, where)
    try:
        for (page, path), want in {**state["said"], **(state["ours"] if ours else {})}.items():
            if (got := pick(s.do("GET", page), path)) != want:
                raise Failed(f"{page} says {path} is {got!r}, and it was {want!r}")
        if lost := state["there"] - {(page, *e) for page, v in s.pages().items() for e in entries(v)}:
            raise Failed(f"{len(lost)} things are not shown any more: " + ", ".join(" ".join(x) for x in sorted(lost)[:8]))
        tag = "sitting %d" % state["n"]
        state["said"].update(s.make(tag, not state["there"]))
        if ours:
            state["ours"].update(s.make_ours(tag))
        # A run's events and a ticket's history go on; what a page lists of them may be its newest.
        state["there"] = {(page, *e) for page, v in s.pages().items() for e in entries(v)}
        state["n"] += 1
    finally:
        s.stop()
    if said := [line for line in s.log.read_text(errors="replace").splitlines() if COMPLAINT.search(line)]:
        raise Failed("its log says:\n    " + "\n    ".join(line[:400] for line in said[:8]))
    print(f"    {len(state['there'])} things there, each kind changed", flush=True)


def check(published, this, where):
    """The four sittings; Failed at the first thing that does not hold."""
    (where / "home" / "repo").mkdir(parents=True)
    git = ["git", "-C", str(where / "home" / "repo"), "-c", "user.name=Person", "-c", "user.email=person@example.com"]
    subprocess.run([*git, "init", "-q", "-b", "main"], check=True)
    subprocess.run([*git, "commit", "-q", "--allow-empty", "-m", "First"], check=True)
    (where / "robot.py").write_text(ROBOT)
    robot = {"id": "robot", "name": "Robot", "command": [sys.executable, str(where / "robot.py")], "allowArgs": True, "signal": {"kind": "none"}}
    (where / "conductor.json").write_text(json.dumps({"catalog": {"agents": [robot]}}))
    state = {"said": {}, "ours": {}, "there": set(), "n": 1}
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
