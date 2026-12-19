#!/usr/bin/env python3
"""The music intake's runner: takes new music from the inbox into the library, unattended.

  intake serve            the daemon (the container's command): a run queue, plus the optional
                          folder watcher and HTTP trigger
  intake trigger [ITEM..] ask the daemon for a run: all of the inbox, or only the named items
  intake run [ITEM..]     one run now, in this process (no daemon needed; for cron and testing)
  intake status           what the daemon is doing, and the last run
  intake health           exit 0 while the daemon is alive (the image's HEALTHCHECK)
  intake install-claude   install or update Claude Code now (serve does it on start)

A run moves the chosen inbox items into <inbox>/.runs/<run>, has the agent sort them into the
library (the process-intake skill, or the plain pipeline with INTAKE_AGENT=none), asks the server
to scan, hands off what was left to INTAKE_HANDOFF, and sends the summary to Telegram (if set up),
the log and stdout. Every setting is an environment variable; see intake/README.md.
"""
import argparse
import datetime as dt
import glob
import hmac
import json
import os
import shutil
import signal
import subprocess
import sys
import threading
import time
import urllib.error
import urllib.request
import uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

HERE = os.path.dirname(os.path.realpath(__file__))   # /usr/local/bin/intake is a symlink
sys.path.insert(0, HERE)
import telegram as tg  # noqa: E402

PARTIAL = (".part", ".!qb", ".crdownload", ".partial", ".download", ".aria2", ".!ut")


def env(name, default=""):
    v = os.environ.get(name, "")
    return v if v.strip() else default


def env_bool(name, default=False):
    v = env(name).lower()
    return default if not v else v in ("1", "true", "yes", "on")


def env_num(name, default, kind=float):
    try:
        return kind(env(name, str(default)))
    except ValueError:
        sys.exit(f"{name} must be a number")


class Config:
    def __init__(self):
        self.library = env("MUSIC_LIBRARY", "/music")
        self.inbox = env("INTAKE_INBOX", "/inbox")
        self.handoff = env("INTAKE_HANDOFF", os.path.join(self.inbox, ".handoff"))
        self.catalog = env("INTAKE_CATALOG", os.path.join(self.library, ".catalog"))
        self.data = env("INTAKE_DATA", "/data")
        self.scripts = env("INTAKE_SCRIPTS", os.path.join(os.path.dirname(HERE), "scripts"))
        self.skill = env("INTAKE_SKILL", os.path.join(os.path.dirname(HERE), "skill", "process-intake"))
        self.agent = env("INTAKE_AGENT", "claude").lower()
        self.unanswered = env("INTAKE_UNANSWERED", "decide").lower()
        self.watch = env_bool("INTAKE_WATCH")
        self.settle_min = env_num("INTAKE_SETTLE_MINUTES", 10)
        self.poll_s = env_num("INTAKE_POLL_SECONDS", 60)
        self.token = env("INTAKE_TRIGGER_TOKEN")
        self.port = env_num("INTAKE_PORT", 8090, int)
        self.model = env("INTAKE_MODEL")
        self.budget = env("INTAKE_BUDGET_USD", "5")
        self.max_hours = env_num("INTAKE_MAX_HOURS", 12)
        self.ask_timeout_min = env_num("INTAKE_ASK_TIMEOUT_MIN", 720, int)
        self.claude_version = env("CLAUDE_CODE_VERSION", "stable")
        self.scan_url = env("SCAN_URL")
        self.scan_token = env("SCAN_TOKEN")
        self.log_days = env_num("INTAKE_LOG_DAYS", 90)
        if self.agent not in ("claude", "none"):
            sys.exit("INTAKE_AGENT must be claude or none")
        if self.unanswered not in ("decide", "handoff"):
            sys.exit("INTAKE_UNANSWERED must be decide or handoff")
        self.runs = os.path.join(self.inbox, ".runs")
        self.logs = os.path.join(self.data, "logs")
        self.triggers = os.path.join(self.data, "triggers")
        self.status_file = os.path.join(self.data, "status.json")
        self.claude = os.path.join(os.path.expanduser("~"), ".local", "bin", "claude")


def log(msg):
    print(f"{dt.datetime.now().strftime('%Y-%m-%d %H:%M:%S')} {msg}", flush=True)


def notify(text):
    """Telegram if it is set up; never fails a run."""
    if not tg.configured():
        return
    try:
        tg.send(text)
    except (RuntimeError, tg.NoReplyChannel) as e:
        log(f"telegram: {e}")


# ------------------------------------------------------------------------------------------- Claude Code

def claude_installed_version(cfg):
    if not os.path.exists(cfg.claude):
        return None
    try:
        out = subprocess.run([cfg.claude, "--version"], capture_output=True, text=True, timeout=60).stdout
        return out.split()[0] if out.strip() else "?"
    except (OSError, subprocess.SubprocessError):
        return None


def install_claude(cfg, force=False):
    """Claude Code is not in the image: install it on first start (into HOME, on the data volume) with the
    official installer, at CLAUDE_CODE_VERSION (stable, latest or a version number). A channel is updated on
    every start; a pinned version is reinstalled when it changes. Returns an error, or None."""
    if cfg.agent != "claude":
        return None
    spec = cfg.claude_version
    spec_file = os.path.join(os.path.expanduser("~"), ".claude-code-version")
    try:
        with open(spec_file) as f:
            installed_spec = f.read().strip()
    except OSError:
        installed_spec = ""
    have = claude_installed_version(cfg)
    if have and not force and installed_spec == spec:
        if spec not in ("stable", "latest"):
            log(f"Claude Code {have}")
            return None
        log(f"Claude Code {have}: checking for an update ({spec})")
        r = subprocess.run([cfg.claude, "install", spec], capture_output=True, text=True, timeout=600)
        if r.returncode != 0:
            log(f"Claude Code update failed, keeping {have}: {(r.stderr or r.stdout).strip()[-300:]}")
        log(f"Claude Code {claude_installed_version(cfg)}")
        return None
    log(f"Installing Claude Code ({spec}) into {os.path.dirname(cfg.claude)}")
    cmd = f"curl -fsSL https://claude.ai/install.sh | bash -s {spec}"
    r = subprocess.run(["bash", "-o", "pipefail", "-c", cmd], capture_output=True, text=True, timeout=900)
    have = claude_installed_version(cfg)
    if r.returncode != 0 or not have:
        return f"Claude Code install failed: {(r.stderr or r.stdout).strip()[-500:]}"
    with open(spec_file, "w") as f:
        f.write(spec)
    log(f"Claude Code {have} installed")
    return None


def link_skill(cfg):
    skills = os.path.join(os.path.expanduser("~"), ".claude", "skills")
    os.makedirs(skills, exist_ok=True)
    link = os.path.join(skills, "process-intake")
    if os.path.islink(link) and os.readlink(link) == cfg.skill:
        return
    if os.path.islink(link) or os.path.isfile(link):
        os.remove(link)
    elif os.path.isdir(link):
        shutil.rmtree(link)
    os.symlink(cfg.skill, link)


# -------------------------------------------------------------------------------------------------- inbox

def is_ignored(name):
    return name.startswith((".", "_", "@", "#"))


def item_state(path):
    """(newest mtime, total size, file count, partial download?) of one inbox item."""
    newest, size, count, partial = 0.0, 0, 0, False
    paths = [path] if os.path.isfile(path) else []
    if not paths:
        for root, dirs, files in os.walk(path):
            dirs[:] = [d for d in dirs if not d.startswith("@")]
            paths.extend(os.path.join(root, f) for f in files)
            try:
                newest = max(newest, os.stat(root).st_mtime)
            except OSError:
                pass
    for p in paths:
        try:
            st = os.stat(p)
        except OSError:
            continue
        newest, size, count = max(newest, st.st_mtime), size + st.st_size, count + 1
        if p.lower().endswith(PARTIAL):
            partial = True
    return newest, size, count, partial


def inbox_items(cfg):
    try:
        names = sorted(os.listdir(cfg.inbox))
    except OSError:
        return []
    return [n for n in names if not is_ignored(n)]


# ---------------------------------------------------------------------------------------------------- runs

class Runner:
    """One run at a time. Requests that arrive during a run are merged into the next one."""

    def __init__(self, cfg):
        self.cfg = cfg
        self.lock = threading.Lock()
        self.wake = threading.Event()
        self.pending = None          # None: nothing; "all"; or a set of item names
        self.current = None
        self.last = None
        self.problem = None          # why runs can't start (no key, no library...), for status
        self.alerted = {}
        self.watcher = {}            # item -> (state, first seen unchanged)
        self.agent = None            # the running agent's process

    # -- requests
    def request(self, items=None, source="trigger"):
        with self.lock:
            if not items:
                self.pending = "all"
            elif self.pending != "all":
                self.pending = (self.pending or set()) | set(items)
        log(f"run requested ({source}): {'the whole inbox' if not items else ', '.join(items)}")
        self.wake.set()

    def take(self):
        with self.lock:
            p, self.pending = self.pending, None
            return p

    # -- status
    def status(self):
        return {"state": "running" if self.current else "idle", "current": self.current,
                "queued": sorted(self.pending) if isinstance(self.pending, set) else self.pending,
                "last": self.last, "problem": self.problem, "agent": self.cfg.agent,
                "watch": self.cfg.watch, "telegram": tg.configured(),
                "inbox": inbox_items(self.cfg), "heartbeat": time.time()}

    def write_status(self):
        tmp = self.cfg.status_file + ".tmp"
        try:
            with open(tmp, "w") as f:
                json.dump(self.status(), f, indent=1, default=str)
            os.replace(tmp, self.cfg.status_file)
        except OSError:
            pass

    def alert_once(self, kind, text):
        """Problems that would repeat on every tick go to Telegram at most every 6 hours."""
        log(text)
        self.problem = text
        if time.time() - self.alerted.get(kind, 0) > 6 * 3600:
            self.alerted[kind] = time.time()
            notify(f"⚠️ {text}")

    # -- the run itself
    def library_problem(self):
        """Why the library can't be written to now, or None. An empty library is fine (a new setup); one that
        has had a catalog and lost it isn't mounted."""
        cfg = self.cfg
        if not os.path.isdir(cfg.library):
            return f"the library ({cfg.library}) is missing. Is it mounted?"
        if os.path.exists(os.path.join(cfg.data, "library-seen")) and \
                not os.path.exists(os.path.join(cfg.catalog, "tracks.csv")):
            return f"the library's catalog ({cfg.catalog}) is gone. Is the library mounted?"
        if not os.access(cfg.library, os.W_OK):
            return f"the library ({cfg.library}) is read-only for the intake (user {os.getuid() if hasattr(os, 'getuid') else '?'})"
        return None

    def prepare(self):
        """At start: make the folders a new setup lacks, so it's clear where things go before the first run.
        The catalog is built by build_catalog, in the worker."""
        cfg = self.cfg
        made = []
        for d in (cfg.data, cfg.logs, cfg.triggers, cfg.inbox, cfg.runs, cfg.handoff):
            if not os.path.isdir(d):
                try:
                    os.makedirs(d)
                    made.append(d)
                except OSError as e:
                    self.alert_once(f"mkdir {d}", f"Music intake: can't create {d}: {e.strerror}")
        if made:
            log("created " + ", ".join(made))
        problem = self.library_problem()
        if problem:
            return self.alert_once("library", f"Music intake: {problem}")
        artists = [n for n in os.listdir(cfg.library) if not is_ignored(n) and os.path.isdir(os.path.join(cfg.library, n))]
        log(f"library {cfg.library}: {len(artists)} artist folder(s)"
            + ("; new music will start it" if not artists else ""))

    def build_catalog(self, logfile):
        """The catalog (tracks.csv), which the trim and the artist spellings need: built once, on a new setup."""
        cfg = self.cfg
        if self.library_problem():
            return
        if os.path.exists(os.path.join(cfg.catalog, "tracks.csv")):
            open(os.path.join(cfg.data, "library-seen"), "a").close()   # from now on, a lost catalog is a fault
            return
        log(f"no catalog yet: building it in {cfg.catalog} (once; a big library takes a while)")
        rc = self.pwsh(["Rebuild-Catalog.ps1"], logfile)
        if os.path.exists(os.path.join(cfg.catalog, "tracks.csv")):
            open(os.path.join(cfg.data, "library-seen"), "a").close()
            log("catalog built")
        else:
            log(f"catalog build failed (exit {rc}); see {logfile}")

    def preflight(self, waiting):
        cfg = self.cfg
        problem = self.library_problem()
        if problem:
            return self.alert_once("library", f"Music intake: {waiting} item(s) waiting, but {problem}") or False
        if cfg.agent == "claude":
            if not (env("ANTHROPIC_API_KEY") or env("CLAUDE_CODE_OAUTH_TOKEN")):
                return self.alert_once("key", f"Music intake: {waiting} item(s) waiting, but neither "
                                       "ANTHROPIC_API_KEY nor CLAUDE_CODE_OAUTH_TOKEN is set.") or False
            if hasattr(os, "geteuid") and os.geteuid() == 0:
                return self.alert_once("root", "Music intake: running as root, which Claude Code refuses for "
                                       "unattended runs. Set user: in the compose file.") or False
            if not claude_installed_version(cfg):
                err = install_claude(cfg)
                if err:
                    return self.alert_once("install", f"Music intake: {err}") or False
        self.problem = None
        self.alerted.clear()
        return True

    def run(self, request):
        cfg = self.cfg
        names = inbox_items(cfg)
        if request != "all":
            missing = sorted(set(request) - set(names))
            if missing:
                log(f"not in the inbox: {', '.join(missing)}")
            names = [n for n in names if n in request]
        ready, partial = [], []
        for n in names:
            (partial if item_state(os.path.join(cfg.inbox, n))[3] else ready).append(n)
        if partial:
            log(f"still downloading, left in the inbox: {', '.join(partial)}")
        if not ready:
            log("nothing to take from the inbox")
            return
        if not self.preflight(len(ready)):
            with self.lock:   # keep the request for the next try
                self.pending = request if self.pending is None else self.pending
            return

        run = dt.datetime.now(dt.timezone.utc).strftime("%Y%m%d-%H%M%S")
        batch = os.path.join(cfg.runs, run)
        os.makedirs(batch)
        os.makedirs(cfg.logs, exist_ok=True)
        os.makedirs(cfg.handoff, exist_ok=True)
        for n in ready:
            os.rename(os.path.join(cfg.inbox, n), os.path.join(batch, n))
        # Downloads keep their own modes; with a group-writable umask, make them group-writable too, so
        # whoever shares the library's group can still edit them once published.
        mask = os.umask(0)
        os.umask(mask)
        if os.name == "posix" and not mask & 0o020:
            subprocess.run(["chmod", "-R", "g+w", batch], check=False)
        self.current = {"run": run, "items": ready, "started": time.time()}
        self.write_status()
        log(f"run {run}: {', '.join(ready)}")
        notify(f"🎵 Intake started ({run}):\n" + "\n".join(f"• {n}" for n in ready))

        self.build_catalog(os.path.join(cfg.logs, f"{run}.catalog.log"))   # if start couldn't

        started = time.time()
        if cfg.agent == "claude":
            summary, footer, ok = self.run_claude(run, batch)
        else:
            summary, footer, ok = self.run_pipeline(run, batch)

        self.scan()
        left = self.clear_batch(run, batch)
        staging = os.path.join(cfg.library, ".staging")
        waiting = len([d for d in os.listdir(staging) if not d.startswith(".")]) if os.path.isdir(staging) else 0
        extra = []
        if waiting:
            extra.append(f"⏸ {waiting} run(s) waiting in .staging (unfinished albums)")
        if left:
            extra.append(f"📥 {len(left)} item(s) moved to {cfg.handoff}: " + "; ".join(left))
        text = summary.strip() + "\n\n" + "\n".join(extra + [f"— {footer} · run {run}"])
        with open(os.path.join(cfg.logs, f"{run}.summary.txt"), "w", encoding="utf-8") as f:
            f.write(text + "\n")
        print(text, flush=True)
        notify(text)
        self.last = {"run": run, "items": ready, "ok": ok, "minutes": round((time.time() - started) / 60, 1),
                     "handed_off": left, "summary": os.path.join(cfg.logs, f"{run}.summary.txt"),
                     "finished": dt.datetime.now(dt.timezone.utc).isoformat(timespec="seconds")}
        self.prune_logs()

    def pwsh(self, args, logfile, extra_env=None, timeout=None):
        cmd = ["pwsh", "-NoProfile", "-File", os.path.join(self.cfg.scripts, args[0])] + args[1:]
        e = dict(os.environ, MUSIC_LIBRARY=self.cfg.library, INTAKE_CATALOG=self.cfg.catalog, **(extra_env or {}))
        with open(logfile, "a", encoding="utf-8") as out:
            try:
                return subprocess.run(cmd, stdout=out, stderr=subprocess.STDOUT, env=e, cwd=self.cfg.library,
                                      timeout=timeout).returncode
            except subprocess.TimeoutExpired:
                out.write(f"\n*** timed out after {timeout} s\n")
                return 124

    def prompt(self, run, batch):
        cfg = self.cfg
        if tg.configured():
            asking = ("You can ask the owner with the ask_user tool (Telegram). "
                      + ("If a question gets no answer, decide it yourself by the skill's 'Defaults when deciding alone', "
                         "and say what you decided in the summary."
                         if cfg.unanswered == "decide" else
                         "If a question gets no answer, leave the item in .held/ for the hand-off."))
        else:
            asking = ("Nobody can be asked: there is no ask_user tool. "
                      + ("Decide every question yourself by the skill's 'Defaults when deciding alone', and say what you "
                         "decided in the summary."
                         if cfg.unanswered == "decide" else
                         "Put every item that would need a question in .held/ for the hand-off."))
        return (f'Run the process-intake skill in UNATTENDED mode - follow its "Unattended mode" section exactly.\n'
                f"Intake batch folder: {batch}\n"
                f"Hand-off folder for anything you cannot finish: {cfg.handoff}\n"
                f"Library: {cfg.library}\n"
                f"Scripts: {cfg.scripts}\n"
                f"Run id: {run}\n"
                f"Questions: {asking}\n")

    def mcp_config(self):
        servers = {}
        if tg.configured():
            servers["intake-telegram"] = {
                "type": "stdio", "command": sys.executable, "args": [os.path.join(HERE, "ask_mcp.py")],
                "env": {k: os.environ[k] for k in os.environ
                        if k.startswith("TELEGRAM_") or k in ("INTAKE_ASK_TIMEOUT_MIN", "INTAKE_DATA")},
                # longer than the longest question, or Claude Code gives up on it
                "timeout": (self.cfg.ask_timeout_min + 10) * 60 * 1000,
            }
        path = os.path.join(self.cfg.data, "mcp.json")
        with open(path, "w") as f:
            json.dump({"mcpServers": servers}, f, indent=1)
        os.chmod(path, 0o600)   # it carries the bot token
        return path

    def run_claude(self, run, batch):
        cfg = self.cfg
        link_skill(cfg)
        os.makedirs(cfg.catalog, exist_ok=True)   # --add-dir wants every folder to exist
        base = os.path.join(cfg.logs, run)
        cmd = [cfg.claude, "-p", self.prompt(run, batch), "--max-budget-usd", cfg.budget,
               "--dangerously-skip-permissions", "--disallowedTools", "AskUserQuestion",
               "--mcp-config", self.mcp_config(), "--strict-mcp-config",
               "--add-dir", batch, "--add-dir", cfg.handoff, "--add-dir", cfg.catalog, "--add-dir", cfg.scripts,
               "--output-format", "json"]
        if cfg.model:
            cmd += ["--model", cfg.model]
        e = dict(os.environ, MUSIC_LIBRARY=cfg.library, INTAKE_CATALOG=cfg.catalog, DISABLE_AUTOUPDATER="1")
        rc = None
        with open(base + ".json", "w") as out, open(base + ".stderr", "w") as err:
            p = self.agent = subprocess.Popen(cmd, stdout=out, stderr=err, cwd=cfg.library, env=e,
                                              start_new_session=True)
            try:
                rc = p.wait(timeout=cfg.max_hours * 3600)
            except subprocess.TimeoutExpired:
                self.stop_agent()
            finally:
                self.agent = None
        try:
            with open(base + ".json") as f:
                res = json.load(f)
        except (OSError, ValueError):
            res = {}
        result = (res.get("result") or "").strip()
        cost = res.get("total_cost_usd")
        bits = [f"${cost:.2f}" if isinstance(cost, (int, float)) else None,
                f"{res['num_turns']} turns" if res.get("num_turns") else None,
                res.get("subtype"), "error" if res.get("is_error") else None]
        footer = " · ".join(b for b in bits if b) or "no result"
        if result:
            return result, footer, rc == 0 and not res.get("is_error")
        why = f"timed out after {cfg.max_hours:g} h" if rc is None else f"exit {rc}"
        try:
            with open(base + ".stderr", encoding="utf-8", errors="replace") as f:
                tail = f.read()[-1200:]
        except OSError:
            tail = ""
        return f"❌ Intake run failed ({why}).\n\n{tail}".strip(), footer, False

    def stop_agent(self):
        p = self.agent
        if not p or p.poll() is not None:
            return
        os.killpg(p.pid, signal.SIGTERM)
        try:
            p.wait(timeout=60)
        except subprocess.TimeoutExpired:
            os.killpg(p.pid, signal.SIGKILL)
            p.wait()

    def run_pipeline(self, run, batch):
        """INTAKE_AGENT=none: the pipeline alone. It publishes what it can parse; the rest is handed off."""
        cfg = self.cfg
        logfile = os.path.join(cfg.logs, f"{run}.log")
        before = set(glob.glob(os.path.join(cfg.catalog, "reports", "intake-*.json")))
        flags = env("INTAKE_PIPELINE_FLAGS").split()   # e.g. -NoTrim -SkipArtistArtFetch
        rc = self.pwsh(["Process-Intake.ps1", "-IntakePath", batch] + flags, logfile,
                       timeout=int(cfg.max_hours * 3600))
        new = sorted(set(glob.glob(os.path.join(cfg.catalog, "reports", "intake-*.json"))) - before)
        rep = {}
        if new:
            try:
                with open(new[-1], encoding="utf-8-sig") as f:
                    rep = json.load(f)
            except (OSError, ValueError):
                pass
        listed = lambda v: [x for x in (v if isinstance(v, list) else [v]) if x]   # PowerShell's JSON: [null], one object...
        published = listed(rep.get("published"))
        problems = listed(rep.get("collisions")) + listed(rep.get("unresolved"))
        trimmed = listed(rep.get("trimmed")) + listed(rep.get("superseded"))
        new_artists = set(listed(rep.get("new_artists")))
        head = "✅" if published and not problems and rc == 0 else "⚠️"
        lines = [f"{head} Intake: {len(published)} album(s) added"
                 + (f" ({len(new_artists)} new artist(s))" if new_artists else "")]
        lines += [f"• {p.get('Artist')} — {p.get('Album')}" + (" (new artist)" if p.get("NewArtist") else "")
                  for p in published]
        if trimmed:
            lines.append("🗑 Trimmed:")
            lines += [f"• {t.get('Artist')} — {t.get('Album') or t.get('Path')}: {t.get('Reason')}" for t in trimmed]
        if problems:
            lines.append("⚠️ Needs you:")
            lines += [f"• {os.path.basename(str(p.get('Src', '')))}: {p.get('Reason')}" for p in problems]
        if rc != 0:
            lines.append(f"❌ The pipeline failed (exit {rc}); see {logfile}")
        return "\n".join(lines), "pipeline only (INTAKE_AGENT=none)", rc == 0

    def scan(self):
        if not (self.cfg.scan_url and self.cfg.scan_token):
            return
        req = urllib.request.Request(self.cfg.scan_url, method="POST", data=b"",
                                     headers={"Authorization": f"Bearer {self.cfg.scan_token}"})
        try:
            urllib.request.urlopen(req, timeout=15).close()
            log("asked the server to scan")
        except (urllib.error.URLError, OSError) as e:
            log(f"scan request failed: {getattr(e, 'reason', e)}")

    def clear_batch(self, run, batch):
        """Junk goes to quarantine; held items and whatever else is left go to the hand-off folder."""
        cfg = self.cfg
        junk = os.path.join(batch, ".junk")
        if os.path.isdir(junk):
            dest = os.path.join(cfg.library, ".quarantine", "intake-junk")
            os.makedirs(dest, exist_ok=True)
            shutil.move(junk, os.path.join(dest, run))
        left = []
        held = os.path.join(batch, ".held")
        sources = [os.path.join(held, n) for n in sorted(os.listdir(held))] if os.path.isdir(held) else []
        sources += [os.path.join(batch, n) for n in sorted(os.listdir(batch)) if n != ".held"]
        for src in sources:
            name = os.path.basename(src)
            dest = os.path.join(cfg.handoff, name)
            if os.path.exists(dest):
                dest = os.path.join(cfg.handoff, f"{name} ({run})")
            shutil.move(src, dest)
            left.append(name)
        for d in (held, batch):
            try:
                os.rmdir(d)
            except OSError:
                pass
        return left

    def prune_logs(self):
        cutoff = time.time() - self.cfg.log_days * 86400
        for p in glob.glob(os.path.join(self.cfg.logs, "*")):
            try:
                if os.stat(p).st_mtime < cutoff:
                    os.remove(p)
            except OSError:
                pass

    # -- the daemon's loops
    def work(self):
        self.build_catalog(os.path.join(self.cfg.logs, "catalog.log"))
        while True:
            self.wake.wait(timeout=60)
            self.wake.clear()
            request = self.take()
            if request is None:
                continue
            try:
                self.run(request)
            except Exception as e:  # keep the daemon alive; say what broke
                log(f"run failed: {type(e).__name__}: {e}")
                notify(f"❌ Intake run failed: {type(e).__name__}: {e}")
            finally:
                self.current = None
                self.write_status()

    def watch(self):
        """INTAKE_WATCH: an item is ready once nothing in it has changed for INTAKE_SETTLE_MINUTES and it holds
        no partial downloads."""
        while True:
            ready = self.watch_once(time.time())
            if ready:
                self.request(ready, "watcher")
            time.sleep(self.cfg.poll_s)

    def watch_once(self, now):
        """One look at the inbox: the items that have been unchanged for long enough."""
        ready, seen = [], {}
        for n in inbox_items(self.cfg):
            state = item_state(os.path.join(self.cfg.inbox, n))
            prev = self.watcher.get(n)
            since = prev[1] if prev and prev[0] == state else now
            seen[n] = (state, since)
            if prev and prev[0] == state and not state[3] and now - since >= self.cfg.settle_min * 60:
                ready.append(n)
        self.watcher = {n: v for n, v in seen.items() if n not in ready}
        return ready

    def triggers(self):
        """`intake trigger` drops a file in INTAKE_DATA/triggers; this picks it up."""
        os.makedirs(self.cfg.triggers, exist_ok=True)
        while True:
            for p in sorted(glob.glob(os.path.join(self.cfg.triggers, "*.json"))):
                try:
                    with open(p) as f:
                        items = json.load(f).get("items") or None
                except (OSError, ValueError):
                    items = None
                try:
                    os.remove(p)
                except OSError:
                    continue
                self.request(items, "intake trigger")
            self.write_status()
            time.sleep(2)


def http_server(runner):
    cfg = runner.cfg

    class Handler(BaseHTTPRequestHandler):
        def reply(self, code, obj):
            body = json.dumps(obj, default=str).encode()
            self.send_response(code)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def authorized(self):
            got = self.headers.get("Authorization", "")
            if hmac.compare_digest(got.encode(), f"Bearer {cfg.token}".encode()):
                return True
            self.reply(401, {"error": "unauthorized"})
            return False

        def do_GET(self):
            if self.path == "/healthz":
                return self.reply(200, {"ok": True})
            if self.path == "/status":
                return self.authorized() and self.reply(200, runner.status())
            self.reply(404, {"error": "not found"})

        def do_POST(self):
            if self.path != "/run":
                return self.reply(404, {"error": "not found"})
            if not self.authorized():
                return
            n = int(self.headers.get("Content-Length") or 0)
            items = None
            if n:
                try:
                    items = json.loads(self.rfile.read(min(n, 65536)) or b"{}").get("items") or None
                except (ValueError, AttributeError):
                    return self.reply(400, {"error": 'body must be JSON: {"items": ["name", ...]}'})
            if items is not None and not (isinstance(items, list) and all(isinstance(i, str) for i in items)):
                return self.reply(400, {"error": "items must be a list of inbox names"})
            runner.request(items, f"HTTP from {self.client_address[0]}")
            self.reply(202, {"queued": items or "all"})

        def log_message(self, fmt, *args):
            pass

    srv = ThreadingHTTPServer(("0.0.0.0", cfg.port), Handler)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    log(f"HTTP trigger on :{srv.server_address[1]} (POST /run, GET /status, GET /healthz)")
    return srv


# --------------------------------------------------------------------------------------------------- CLI

def cmd_serve(cfg):
    for d in (cfg.data, cfg.logs, cfg.triggers):
        os.makedirs(d, exist_ok=True)
    runner = Runner(cfg)
    err = install_claude(cfg)
    if err:
        runner.alert_once("install", f"Music intake: {err}")
    log(f"library {cfg.library} · inbox {cfg.inbox} · hand-off {cfg.handoff} · agent {cfg.agent}"
        f" · Telegram {'on' if tg.configured() else 'off'} · unanswered questions: {cfg.unanswered}")
    runner.prepare()
    # A run interrupted by a restart: its items go back to the inbox, and a run starts for them.
    if os.path.isdir(cfg.runs):
        for run in sorted(os.listdir(cfg.runs)):
            batch = os.path.join(cfg.runs, run)
            back = [n for n in os.listdir(batch) if not n.startswith(".")]
            for n in back:
                dest = os.path.join(cfg.inbox, n)
                os.rename(os.path.join(batch, n), dest if not os.path.exists(dest) else f"{dest} ({run})")
            runner.clear_batch(run, batch)   # its .held/ and .junk/, and removes the folder
            if back:
                log(f"run {run} was interrupted; {len(back)} item(s) back in the inbox")
                runner.request(back, "restart")
    if cfg.token:
        http_server(runner)
    else:
        log("HTTP trigger off (set INTAKE_TRIGGER_TOKEN to turn it on)")
    if cfg.watch:
        log(f"watching {cfg.inbox} (ready after {cfg.settle_min:g} min unchanged)")
        threading.Thread(target=runner.watch, daemon=True).start()
    threading.Thread(target=runner.triggers, daemon=True).start()
    def stop(*_):
        log("stopping")
        runner.stop_agent()
        sys.exit(0)
    signal.signal(signal.SIGTERM, stop)
    runner.work()


def cmd_trigger(cfg, items):
    os.makedirs(cfg.triggers, exist_ok=True)
    path = os.path.join(cfg.triggers, f"{time.time():.3f}-{uuid.uuid4().hex[:6]}.json")
    with open(path + ".tmp", "w") as f:
        json.dump({"items": items}, f)
    os.replace(path + ".tmp", path)
    print("queued: " + (", ".join(items) if items else "the whole inbox"))


def cmd_run(cfg, items):
    runner = Runner(cfg)
    runner.prepare()
    if cfg.agent == "claude" and not claude_installed_version(cfg):
        err = install_claude(cfg)
        if err:
            sys.exit(err)
    lock = os.path.join(cfg.data, "run.lock")
    try:
        import fcntl
        fh = open(lock, "w")
        try:
            fcntl.flock(fh, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except OSError:
            sys.exit("a run is already in progress (use `intake trigger` to queue one)")
    except ImportError:
        pass
    runner.run(items or "all")
    return 0 if (runner.last or {}).get("ok", True) else 1


def cmd_status(cfg):
    try:
        with open(cfg.status_file) as f:
            st = json.load(f)
    except (OSError, ValueError):
        sys.exit("no status yet: is the daemon (intake serve) running?")
    age = time.time() - st.pop("heartbeat", 0)
    st["daemon"] = "alive" if age < 120 else f"silent for {int(age)} s"
    print(json.dumps(st, indent=2, ensure_ascii=False))


def cmd_health(cfg):
    try:
        with open(cfg.status_file) as f:
            age = time.time() - json.load(f).get("heartbeat", 0)
    except (OSError, ValueError):
        return 1
    return 0 if age < 120 else 1


def main():
    ap = argparse.ArgumentParser(prog="intake", description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = ap.add_subparsers(dest="cmd", required=True)
    sub.add_parser("serve")
    for name in ("trigger", "run"):
        sub.add_parser(name).add_argument("items", nargs="*", help="inbox item names (default: all)")
    sub.add_parser("status")
    sub.add_parser("health")
    sub.add_parser("install-claude")
    a = ap.parse_args()
    os.umask(int(env("INTAKE_UMASK", "002"), 8))
    cfg = Config()
    if a.cmd == "serve":
        cmd_serve(cfg)
    elif a.cmd == "trigger":
        cmd_trigger(cfg, a.items)
    elif a.cmd == "run":
        sys.exit(cmd_run(cfg, a.items))
    elif a.cmd == "status":
        cmd_status(cfg)
    elif a.cmd == "health":
        sys.exit(cmd_health(cfg))
    elif a.cmd == "install-claude":
        err = install_claude(cfg, force=True)
        if err:
            sys.exit(err)


if __name__ == "__main__":
    main()
