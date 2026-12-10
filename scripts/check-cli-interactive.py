#!/usr/bin/env python3
"""Linux PTY acceptance check against an isolated real Edda server.

Usage: python3 scripts/check-cli-interactive.py CLI_BINARY SERVER_BINARY
Only temporary folders, credentials and a localhost server are used.
"""
import errno
import fcntl
import re
import struct
import termios
import json
import os
from pathlib import Path
import pty
import select
import signal
import shutil
import socket
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request

CLI, SERVER = map(lambda p: str(Path(p).resolve()), sys.argv[1:])
REPO = Path(__file__).resolve().parents[1]


def command(env, *args, cwd=None, ok=True):
    result = subprocess.run([CLI, *map(str, args)], env=env, cwd=cwd,
                            stdin=subprocess.DEVNULL, capture_output=True,
                            text=True, timeout=15)
    if ok:
        assert result.returncode == 0, (args, result.stdout, result.stderr)
    else:
        assert result.returncode != 0, args
    return result.stdout


def dialogue(env, args, steps, cwd=None, ok=True):
    pid, fd = pty.fork()
    if pid == 0:
        if cwd:
            os.chdir(cwd)
        os.execve(CLI, [CLI, *map(str, args)], env)
    transcript = b""
    pending = b""
    deadline = time.monotonic() + 15
    status = None

    def read():
        nonlocal transcript, pending
        if time.monotonic() > deadline:
            raise AssertionError((args, "terminal timeout", transcript.decode(errors="replace")))
        if select.select([fd], [], [], .1)[0]:
            try:
                data = os.read(fd, 65536)
            except OSError as exc:
                if exc.errno != errno.EIO:
                    raise
                return False
            if not data:
                return False
            transcript += data
            pending += data
        return True

    try:
        for prompt, answer in steps:
            needle = prompt.encode()
            while needle not in pending:
                assert read(), (args, "missing prompt", prompt, transcript)
            pending = pending.split(needle, 1)[1]
            os.write(fd, (answer() if callable(answer) else answer).encode())
        while read():
            pass
        _, status = os.waitpid(pid, 0)
        assert (os.waitstatus_to_exitcode(status) == 0) == ok, (args, transcript)
        return transcript.decode(errors="replace")
    finally:
        os.close(fd)
        if status is None:
            try:
                os.kill(pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            os.waitpid(pid, 0)


def terminal_command(env, args, columns=80):
    """Real TTY output with explicit dimensions; no input prompts are expected."""
    master, slave = pty.openpty()
    fcntl.ioctl(slave, termios.TIOCSWINSZ, struct.pack("HHHH", 24, columns, 0, 0))
    process = subprocess.Popen([CLI, *map(str, args)], env=env,
                               stdin=subprocess.DEVNULL, stdout=slave, stderr=slave)
    os.close(slave)
    captured = bytearray()
    deadline = time.monotonic() + 15
    try:
        while time.monotonic() < deadline:
            if select.select([master], [], [], .1)[0]:
                try:
                    chunk = os.read(master, 65536)
                except OSError as exc:
                    if exc.errno == errno.EIO:
                        break
                    raise
                if not chunk:
                    break
                captured.extend(chunk)
        else:
            raise AssertionError("TTY command timed out")
        assert process.wait(timeout=2) == 0, captured
        return captured.decode()
    finally:
        os.close(master)
        if process.poll() is None:
            process.kill()
            process.wait()


with tempfile.TemporaryDirectory(prefix="edda-cli-acceptance-") as directory:
    root = Path(directory)
    static = root / "static"
    static.mkdir()
    (static / "index.html").write_text("Edda test")
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        port = sock.getsockname()[1]
    url = f"http://127.0.0.1:{port}"
    env = {k: v for k, v in os.environ.items()
           if not k.startswith(("OPEN_EDDA_", "WRITER_"))}
    env.update(XDG_CONFIG_HOME=str(root / "config"),
               OPEN_EDDA_ADDR=f"127.0.0.1:{port}",
               OPEN_EDDA_SECRET="isolated-acceptance-secret-at-least-32-bytes",
               OPEN_EDDA_API_KEY_ENCRYPTION_SECRET="isolated-encryption-secret-at-least-32-bytes",
               OPEN_EDDA_DB_PATH=str(root / "data" / "edda.db"),
               OPEN_EDDA_DATA_DIR=str(root / "data"),
               OPEN_EDDA_MIGRATIONS_PATH=str(REPO / "migrations"),
               OPEN_EDDA_STATIC_PATH=str(static),
               OPEN_EDDA_BOOTSTRAP_EMAIL="test@example.invalid",
               OPEN_EDDA_BOOTSTRAP_PASSWORD="isolated-test-password")
    (root / "data").mkdir()
    with (root / "server.log").open("w") as log:
        server = subprocess.Popen([SERVER], env=env, stdout=log, stderr=log)
        try:
            for _ in range(100):
                try:
                    urllib.request.urlopen(url, timeout=.2).close()
                    break
                except (OSError, urllib.error.URLError):
                    assert server.poll() is None, (root / "server.log").read_text()
                    time.sleep(.05)
            else:
                raise AssertionError("test server did not start")

            output = dialogue(env, ["login"], [
                ("Server URL:", url + "\n"),
                ("Email:", "test@example.invalid\n"),
                ("Password:", "isolated-test-password\n")])
            assert "isolated-test-password" not in output
            source = root / "book"
            source.mkdir()
            (source / "chapter.md").write_text("Original chapter\n")
            (source / "local-only.txt").write_text("Keep local\n")
            dialogue(env, ["send", "--exclude", "local-only.txt"], [
                ("Project folder", "\n"),
                ("(new / existing)", "new\n"),
                ("New project title", "Книга\n")], cwd=source)
            state = json.loads((source / ".edda" / "checkout.json").read_text())
            original = state["base"]["id"]
            dialogue(env, ["send", source], [])
            assert not any(x["path"] == "local-only.txt" for x in state["base"]["entries"])
            assert "Книга" in command(env, "projects")
            projects = json.loads(command(env, "projects", "--json"))
            assert len(projects) == 1
            other = root / "other"
            dialogue(env, ["get"], [("New destination folder", str(other) + "\n"),
                                     ("Project number or ID", "1\n")])
            assert (other / "chapter.md").read_text() == "Original chapter\n"
            assert not (other / "local-only.txt").exists()
            command(env, "get", other, "--project", projects[0]["id"], ok=False)
            dialogue(env, ["status"], [], cwd=other)
            # Wait for the real CLI to start and ask for the destination.
            # Replace its selected source before it can enter the rename path.
            selected = other / "chapter.md"
            displaced = other / "original.md"
            checkout = other / ".edda" / "checkout.json"
            before_move = checkout.read_bytes()
            selected_stat = selected.stat()

            def replace_move_source():
                selected.rename(displaced)
                selected.write_bytes(displaced.read_bytes())
                return "renamed.md\n"

            transcript = dialogue(env, ["move", other, "--from", "chapter.md", "--expect-source",
                                       f"{selected_stat.st_dev}:{selected_stat.st_ino}"],
                                  [("Destination relative path", replace_move_source)], ok=False)
            assert "expected move file changed" in transcript, transcript
            assert not (other / "renamed.md").exists()
            assert selected.stat().st_ino != selected_stat.st_ino
            assert displaced.stat().st_ino == selected_stat.st_ino
            assert checkout.read_bytes() == before_move
            displaced.replace(selected)
            dialogue(env, ["move", other], [("Source relative path", "chapter.md\n"),
                                            ("Destination relative path", "renamed.md\n")])
            command(env, "send", other)
            dialogue(env, ["take"], [], cwd=source)
            assert (source / "renamed.md").exists()
            (source / "renamed.md").write_text("Local edit\n")
            (other / "renamed.md").write_text("Remote edit\n")
            command(env, "send", other)
            command(env, "take", source, ok=False)
            assert "Conflict" in command(env, "conflicts", source)
            dialogue(env, ["resolve", source], [("Conflict path", "renamed.md\n"),
                                                ("Use version", "remote\n")])
            command(env, "take", source)
            assert (source / "renamed.md").read_text() == "Remote edit\n"
            assert "VERSION" in command(env, "history", source)
            assert len(json.loads(command(env, "history", source, "--json"))["versions"]) >= 3
            dialogue(env, ["restore", source], [("Version ID", original + "\n")])
            command(env, "take", source)
            assert (source / "chapter.md").read_text() == "Original chapter\n"
            assert (source / "local-only.txt").read_text() == "Keep local\n"
            oneoff = root / "oneoff"
            oneoff.mkdir()
            (oneoff / "note.md").write_text("Import me\n")
            assert "1 files" in command(env, "import", oneoff, "--dry-run")
            assert json.loads(command(env, "import", oneoff, "--dry-run", "--json"))["entries"]
            dialogue(env, ["create"], [("Project title", "One-time\n")])
            projects = json.loads(command(env, "projects", "--json"))
            one_id = next(p["id"] for p in projects if p["title"] == "One-time")
            dialogue(env, ["import", oneoff], [("Project number or ID", "\x03")], ok=False)
            dialogue(env, ["import", oneoff], [("Project number or ID", one_id + "\n")])
            assert (oneoff / ".edda" / "checkout.json").exists()
            nested = oneoff / "nested" / "inside"
            nested.mkdir(parents=True)
            assert one_id in dialogue(env, ["status", "--verbose"], [], cwd=nested)
            dialogue(env, ["send"], [], cwd=nested)
            dialogue(env, ["take"], [], cwd=nested)
            assert not (nested / ".edda").exists()
            second = root / "second"
            second.mkdir()
            (second / "note.md").write_text("Attached\n")
            created = json.loads(command(env, "create", "--title", "Attached", "--json"))
            dialogue(env, ["attach", second], [("Project number or ID", created["id"] + "\n")])
            command(env, "send", second)
            # Cancellation before project creation must leave source and server unchanged.
            cancelled = root / "cancelled"
            cancelled.mkdir()
            before = command(env, "projects", "--json")
            dialogue(env, ["send", cancelled], [("(new / existing)", "\x04")], ok=False)
            dialogue(env, ["send", cancelled], [("(new / existing)", "new\n"),
                                                ("New project title", "\x03")], ok=False)
            assert not (cancelled / ".edda").exists()
            assert command(env, "projects", "--json") == before
            backup = root / "backup"
            dialogue(env, ["backup"], [("SQLite database file", env["OPEN_EDDA_DB_PATH"] + "\n"),
                                       ("Object data directory", env["OPEN_EDDA_DATA_DIR"] + "\n"),
                                       ("New backup directory", str(backup) + "\n")])
            dialogue(env, ["verify-backup"], [("Backup directory", str(backup) + "\n")])
            dialogue(env, ["restore-backup"], [("Backup directory", str(backup) + "\n"),
                                               ("New restored data directory", str(root / "restored") + "\n")])
            local = root / "prototype"
            shutil.copytree(REPO / "fileproject" / "testdata" / "partial", local)
            dialogue(env, ["init"], [("Project folder", "\n"),
                                      ("Project title", "Local prototype\n")], cwd=local)
            dialogue(env, ["ids"], [("IDs action", "sync\n"),
                                     ("Project folder", "\n")], cwd=local)
            dialogue(env, ["checkpoint"], [("Project folder", "\n"),
                                            ("Checkpoint note", "Original\n")], cwd=local)
            checkpoints = json.loads(command(env, "history", local, "--json"))
            checkpoint = checkpoints[0]["id"]
            original_local = (local / "story" / "chapter-01.md").read_text()
            (local / "story" / "chapter-01.md").write_text("Changed locally\n")
            dialogue(env, ["diff", local], [("Source checkpoint ID", checkpoint + "\n")])
            dialogue(env, ["save"], [("Project folder", "\n"),
                                      ("Checkpoint note", "Changed\n")], cwd=local)
            dialogue(env, ["files"], [("Project folder", "\n")], cwd=local)
            dialogue(env, ["restore", local], [("Checkpoint ID", checkpoint + "\n")])
            assert (local / "story" / "chapter-01.md").read_text() == original_local
            # Every command has useful help without input, connection or side effects.
            for name in ("login logout projects create attach get send take status history restore "
                         "conflicts resolve move import backup verify-backup restore-backup init "
                         "ids save checkpoint files diff").split():
                assert "edda " in command(env, name, "--help")
                assert command(env, "help", name) == command(env, name, "--help")
            # Presentation must work in a real terminal and stay clean in pipes.
            terminal_env = dict(env, TERM="xterm-256color")
            terminal_env.pop("NO_COLOR", None)
            terminal_env.pop("COLOR", None)
            tty_help = terminal_command(terminal_env, [])
            assert "\x1b[1m" in tty_help
            assert "\x1b" not in terminal_command(terminal_env, ["--no-color"])
            assert "\x1b" not in terminal_command(dict(terminal_env, NO_COLOR="1"), [])
            assert "\x1b" not in terminal_command(dict(terminal_env, TERM="dumb"), [])
            tty_status = terminal_command(terminal_env, ["status", source], columns=48)
            assert "\r\x1b[2K" in tty_status, tty_status
            assert "Project status" in tty_status
            plain_status = command(terminal_env, "status", source)
            assert "\x1b" not in plain_status and "Scanning" not in plain_status
            online = json.loads(command(terminal_env, "status", source, "--json"))
            assert online["schema_version"] == 1 and online["remote"]["state"] == "checked"
            offline = json.loads(command(terminal_env, "status", source, "--offline", "--json"))
            assert offline["remote"]["state"] == "offline"
            # Exercise a bounded progress bar, then ensure the final result
            # survives clearing the transient line.
            (other / "tty-change.md").write_text("new remote content")
            command(env, "take", other)
            command(env, "send", other)
            tty_take = terminal_command(terminal_env, ["take", source], columns=80)
            assert re.search(r"\[[#-]{12}\]", tty_take), tty_take
            assert "Server changes received." in tty_take, tty_take
            assert (source / "tty-change.md").read_text() == "new remote content"
            command(env, "logout")
            print("PASS: real server + terminal login; first send; project selection; get; status; move and guarded source replacement; "
                  "send/take; conflicts/resolve; history/restore; create/attach/import; human/JSON output; "
                  "exclusion preservation; cancellation; backup/verify/restore; local prototype workflows; all command help; TTY colors/progress, NO_COLOR, narrow terminals, plain pipes and status JSON; logout")
        finally:
            server.terminate()
            server.wait(timeout=5)
