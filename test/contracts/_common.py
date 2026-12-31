"""Shared helpers for executable E2E contract tests against the built instill binary."""

import atexit
import csv
import json
import os
import pathlib
import pty
import re
import select
import shlex
import shutil
import socket
import stat
import subprocess
import tempfile
import time
_ANSI_RE = re.compile(r"\x1b\[[0-9;?]*[A-Za-z]")
_VERSION_RE = re.compile(r"(\d+)\.(\d+)\.(\d+)")


def find_apm_bin(min_version: tuple[int, int, int] = (0, 35, 0)) -> str:
    """Locate an `apm` binary meeting *min_version* from APM_BIN or PATH."""
    candidates: list[str] = []
    if env_bin := os.environ.get("APM_BIN"):
        candidates.append(env_bin)
    for directory in os.environ.get("PATH", "").split(os.pathsep):
        if not directory:
            continue
        candidate = os.path.join(directory, "apm")
        if os.path.isfile(candidate) and os.access(candidate, os.X_OK) and candidate not in candidates:
            candidates.append(candidate)

    seen_versions: list[str] = []
    for candidate in candidates:
        try:
            res = subprocess.run([candidate, "--version"], capture_output=True, text=True, timeout=5)
        except (OSError, subprocess.SubprocessError):
            continue
        match = _VERSION_RE.search(res.stdout + "\n" + res.stderr)
        if not match:
            continue
        ver = tuple(int(part) for part in match.groups())
        seen_versions.append(f"{candidate} ({'.'.join(map(str, ver))})")
        if ver >= min_version:
            return os.path.abspath(candidate)

    raise RuntimeError(
        f"no apm >= {'.'.join(map(str, min_version))} found in APM_BIN/PATH; checked: {', '.join(seen_versions) or 'none'}"
    )


def path_with_apm(apm_bin: str, base_path: str | None = None) -> str:
    apm_path = pathlib.Path(apm_bin)
    if apm_path.name != "apm":
        shim_dir = pathlib.Path(tempfile.mkdtemp(prefix="instill-apm-shim-"))
        atexit.register(shutil.rmtree, shim_dir, True)
        shim = shim_dir / "apm"
        shim.write_text(f"#!/bin/sh\nexec {shlex.quote(str(apm_path))} \"$@\"\n")
        shim.chmod(shim.stat().st_mode | stat.S_IEXEC)
        apm_dir = str(shim_dir)
    else:
        apm_dir = str(apm_path.parent)
    current = base_path if base_path is not None else os.environ.get("PATH", "")
    return apm_dir + os.pathsep + current


def run_overwrite_apply(binary: str, proj: pathlib.Path, env: dict[str, str], timeout: float = 30.0) -> tuple[int, str]:
    master, slave = pty.openpty()
    proc = subprocess.Popen(
        [binary, "pick", "--overwrite"],
        cwd=proj,
        env=env,
        stdin=slave,
        stdout=slave,
        stderr=slave,
        close_fds=True,
    )
    os.close(slave)
    out = bytearray()
    sent_apply = False
    deadline = time.time() + timeout
    while time.time() < deadline:
        r, _, _ = select.select([master], [], [], 0.1)
        if r:
            try:
                chunk = os.read(master, 4096)
                if not chunk:
                    break
                out.extend(chunk)
            except OSError:
                break
        text = _ANSI_RE.sub("", out.decode("utf-8", "replace"))
        if not sent_apply and "a applies the complete selection" in text:
            os.write(master, b"a")
            sent_apply = True
        if proc.poll() is not None:
            break
    while True:
        r, _, _ = select.select([master], [], [], 0.1)
        if not r:
            break
        try:
            chunk = os.read(master, 4096)
            if not chunk:
                break
            out.extend(chunk)
        except OSError:
            break
    os.close(master)
    if proc.poll() is None:
        proc.kill()
        raise RuntimeError("timed out waiting for instill pick --overwrite")
    return proc.returncode, _ANSI_RE.sub("", out.decode("utf-8", "replace"))



# ---------------------------------------------------------------------------
# Tier 2 harness: isolated workspaces, git-daemon fixtures, PTY driver.
# ---------------------------------------------------------------------------


def expect(condition: bool, label: str, failures: list[str]) -> None:
    """Record *label* as a failure (and print it) when *condition* is false."""
    if not condition:
        failures.append(label)
        print(f"FAIL: {label}")


def write_text(path: pathlib.Path, content: str) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(content)


def read_csv_rows(path: pathlib.Path) -> list[dict[str, str]]:
    with path.open(newline="") as handle:
        return list(csv.DictReader(handle))


def snapshot_tree(root: pathlib.Path) -> dict[str, bytes]:
    """Map every file under *root* (relative path -> bytes) for untouched checks."""
    snapshot: dict[str, bytes] = {}
    if not root.is_dir():
        return snapshot
    for path in sorted(root.rglob("*")):
        if path.is_file() and not path.is_symlink():
            snapshot[str(path.relative_to(root))] = path.read_bytes()
    return snapshot


class Workspace:
    """Isolated HOME + Library + project for one contract case."""

    def __init__(self, base: pathlib.Path, name: str, apm_bin: str):
        self.root = base / name
        self.home = self.root / "home"
        self.lib = self.root / "library"
        self.proj = self.root / "project"
        for directory in (self.home, self.lib, self.proj):
            directory.mkdir(parents=True, exist_ok=True)
        self.apm_bin = apm_bin

    def env(self, extra: dict[str, str] | None = None) -> dict[str, str]:
        env = dict(os.environ)
        env["HOME"] = str(self.home)
        env["INSTILL_LIBRARY_PATH"] = str(self.lib)
        env["PATH"] = path_with_apm(self.apm_bin, env.get("PATH", ""))
        env["TERM"] = "xterm-256color"
        if extra:
            env.update(extra)
        return env

    def run(
        self,
        binary: str,
        *args: str,
        cwd: pathlib.Path | None = None,
        input: str | None = None,
        env_extra: dict[str, str] | None = None,
        timeout: float = 60.0,
    ) -> subprocess.CompletedProcess[str]:
        return subprocess.run(
            [binary, *args],
            cwd=cwd or self.proj,
            env=self.env(env_extra),
            input=input,
            capture_output=True,
            text=True,
            timeout=timeout,
        )


def make_workspace(base: pathlib.Path, name: str, apm_bin: str) -> Workspace:
    return Workspace(base, name, apm_bin)


def seed_skill(lib: pathlib.Path, name: str, description: str, body: str | None = None) -> None:
    write_text(
        lib / "skills" / name / "SKILL.md",
        f"---\nname: {name}\ndescription: {description}\n---\n{body or f'# {name}\\n'}",
    )


def seed_plugin(lib: pathlib.Path, name: str, description: str) -> None:
    write_text(
        lib / "plugins" / name / ".claude-plugin" / "plugin.json",
        json.dumps({"name": name, "version": "1.0.0", "description": description}),
    )


def seed_instruction(lib: pathlib.Path, name: str, description: str) -> None:
    write_text(
        lib / "instructions" / name / "INSTRUCTION.md",
        f"---\nname: {name}\ndescription: {description}\n---\n# {name}\n",
    )


def seed_mcp_stdio(lib: pathlib.Path, name: str, command: str, description: str) -> None:
    write_text(
        lib / "mcp" / name / "config.json",
        json.dumps({"transport": "stdio", "command": command, "description": description}),
    )


def scan_library(ws: Workspace, binary: str) -> subprocess.CompletedProcess[str]:
    return ws.run(binary, "library", "scan")


def git_env() -> dict[str, str]:
    return {
        "GIT_AUTHOR_NAME": "instill-contract",
        "GIT_AUTHOR_EMAIL": "contract@example.invalid",
        "GIT_COMMITTER_NAME": "instill-contract",
        "GIT_COMMITTER_EMAIL": "contract@example.invalid",
        "GIT_CONFIG_NOSYSTEM": "1",
    }


def git_run(repo: pathlib.Path, *args: str, check: bool = True) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        ["git", *args],
        cwd=repo,
        env={**os.environ, **git_env()},
        capture_output=True,
        text=True,
        check=check,
    )


def init_bare(path: pathlib.Path, branch: str = "main") -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    git_run(path.parent, "init", "--bare", "-b", branch, str(path))


def init_work(path: pathlib.Path, branch: str = "main") -> None:
    path.mkdir(parents=True, exist_ok=True)
    git_run(path, "init", "-b", branch)


def commit_all(repo: pathlib.Path, message: str) -> str:
    git_run(repo, "add", "-A")
    git_run(repo, "commit", "-qm", message)
    return git_run(repo, "rev-parse", "HEAD").stdout.strip()


def push_origin(repo: pathlib.Path) -> None:
    git_run(repo, "push", "-q", "origin", "main")


def free_port() -> int:
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


class GitDaemon:
    """Local `git daemon` serving bare repos over git:// for offline fixtures."""

    def __init__(self, base_path: pathlib.Path):
        self.base_path = base_path
        self.port = free_port()
        self.pid_file = base_path.parent / "git-daemon.pid"
        self._started = False

    def __enter__(self) -> "GitDaemon":
        self.start()
        return self

    def __exit__(self, *exc: object) -> None:
        self.stop()

    def start(self) -> None:
        self.base_path.mkdir(parents=True, exist_ok=True)
        self.pid_file.parent.mkdir(parents=True, exist_ok=True)
        subprocess.run(
            [
                "git",
                "daemon",
                "--export-all",
                f"--base-path={self.base_path}",
                f"--port={self.port}",
                "--reuseaddr",
                "--detach",
                f"--pid-file={self.pid_file}",
            ],
            check=True,
            capture_output=True,
            text=True,
        )
        self._started = True
        deadline = time.time() + 10.0
        while time.time() < deadline:
            probe = subprocess.run(
                ["git", "ls-remote", self.url("__readiness__"), "HEAD"],
                capture_output=True,
                text=True,
            )
            if probe.returncode == 0 or "not exported" in (probe.stderr or ""):
                return
            time.sleep(0.1)
        raise RuntimeError("git daemon did not become ready")

    def url(self, name: str) -> str:
        return f"git://127.0.0.1:{self.port}/{name}.git"

    def stop(self) -> None:
        if self._started and self.pid_file.is_file():
            try:
                os.kill(int(self.pid_file.read_text().strip()), 15)
            except (ValueError, OSError):
                pass
            self._started = False


class PtySession:
    """Drive an interactive instill command on a PTY (stdin+stdout+stderr)."""

    def __init__(self, argv: list[str], cwd: pathlib.Path, env: dict[str, str], timeout: float = 30.0):
        self.master, slave = pty.openpty()
        self.proc = subprocess.Popen(
            argv,
            cwd=cwd,
            env=env,
            stdin=slave,
            stdout=slave,
            stderr=slave,
            close_fds=True,
        )
        os.close(slave)
        self.out = bytearray()
        self.deadline = time.time() + timeout

    def _pump(self, seconds: float) -> None:
        end = time.time() + seconds
        while time.time() < end:
            r, _, _ = select.select([self.master], [], [], 0.1)
            if r:
                try:
                    chunk = os.read(self.master, 4096)
                except OSError:
                    return
                if not chunk:
                    return
                self.out.extend(chunk)

    def text(self) -> str:
        return _ANSI_RE.sub("", self.out.decode("utf-8", "replace"))

    def wait_for(self, needle: str, timeout: float | None = None) -> bool:
        end = time.time() + (timeout if timeout is not None else max(0.0, self.deadline - time.time()))
        while time.time() < end:
            if needle in self.text():
                return True
            self._pump(0.2)
        return needle in self.text()

    def send(self, data: bytes) -> None:
        os.write(self.master, data)

    def finish(self) -> tuple[int, str]:
        while self.proc.poll() is None and time.time() < self.deadline:
            self._pump(0.2)
        if self.proc.poll() is None:
            self.proc.kill()
            raise RuntimeError(f"timed out waiting for {self.proc.args!r}")
        self._pump(0.3)
        os.close(self.master)
        return self.proc.returncode, self.text()


def failing_apm_shim(directory: pathlib.Path) -> pathlib.Path:
    """An `apm` that answers --version but fails every other command."""
    directory.mkdir(parents=True, exist_ok=True)
    shim = directory / "apm"
    shim.write_text(
        "#!/bin/sh\n"
        'if [ "$1" = "--version" ]; then echo "apm 1.0.2"; exit 0; fi\n'
        'echo "shim: failing command: $*" >&2\n'
        "exit 1\n"
    )
    shim.chmod(shim.stat().st_mode | stat.S_IEXEC)
    return directory
