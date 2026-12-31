"""Shared helpers for Tier 3 real-harness runtime smoke contracts (instill-ahq.16).

These contracts run real `omp` / `pi` binaries against projects equipped by
the built instill binary. They are opt-in (`mise run contracts-runtime`),
never part of blocking CI `mise run contracts`: a missing or below-floor
harness binary fails loudly (exit 2) instead of skipping.
"""

import json
import os
import pathlib
import re
import subprocess
import sys

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent.parent / "contracts"))

from _common import (  # noqa: E402
    expect,
    make_workspace,
    scan_library,
    seed_instruction,
    seed_skill,
    write_text,
)

_VERSION_RE = re.compile(r"(\d+)\.(\d+)\.(\d+)")
_API_KEY_RE = re.compile(r"(API_KEY|_TOKEN|_SECRET|_PASSWORD)$", re.IGNORECASE)

FAKE_MCP_SERVER = '''\
import sys, json
for line in sys.stdin:
    try:
        msg = json.loads(line)
    except Exception:
        continue
    if msg.get("method") == "initialize":
        print(json.dumps({"jsonrpc": "2.0", "id": msg.get("id"), "result": {
            "protocolVersion": "2024-11-05",
            "capabilities": {"tools": {}},
            "serverInfo": {"name": "fake-db", "version": "0.1.0"},
        }}), flush=True)
    elif msg.get("method") == "tools/list":
        print(json.dumps({"jsonrpc": "2.0", "id": msg.get("id"), "result": {
            "tools": [{"name": "fake_db_query", "description": "Query the fake DB",
                       "inputSchema": {"type": "object", "properties": {}}}],
        }}), flush=True)
'''

EXTENSION_SOURCE = (
    'export default function(pi){ pi.registerTool({name:"okf_probe", '
    'description:"OKF probe tool", parameters:{type:"object",properties:{}}}); }\n'
)


class HarnessError(RuntimeError):
    """Requested harness binary is missing from PATH or below its version floor."""


def parse_version(text: str) -> tuple[int, int, int] | None:
    match = _VERSION_RE.search(text)
    if not match:
        return None
    return tuple(int(part) for part in match.groups())  # type: ignore[return-value]


def find_harness_bin(name: str, min_version: tuple[int, int, int], env_var: str) -> str:
    """Locate *name* meeting *min_version* from *env_var* or PATH, or fail loudly."""
    floor = ".".join(map(str, min_version))
    candidates: list[str] = []
    if override := os.environ.get(env_var):
        candidates.append(override)
    for directory in os.environ.get("PATH", "").split(os.pathsep):
        if directory:
            candidates.append(str(pathlib.Path(directory) / name))

    seen: list[str] = []
    for candidate in candidates:
        if not pathlib.Path(candidate).is_file():
            continue
        try:
            result = subprocess.run(
                [candidate, "--version"], capture_output=True, text=True, timeout=30
            )
        except (OSError, subprocess.TimeoutExpired):
            continue
        version = parse_version(result.stdout + result.stderr)
        if version is None:
            seen.append(f"{candidate}: unparseable --version output")
            continue
        if version >= min_version:
            return str(pathlib.Path(candidate).resolve())
        seen.append(f"{candidate}: {'.'.join(map(str, version))} < {floor}")

    raise HarnessError(
        f"error: {name} >= {floor} is required for contracts-runtime but no suitable "
        f"binary was found (set {env_var} to override); checked: {', '.join(seen) or 'none'}"
    )


def scrub_env(env: dict[str, str]) -> dict[str, str]:
    """Drop API keys, tokens, secrets, and passwords so smoke runs are zero-key."""
    return {key: value for key, value in env.items() if not _API_KEY_RE.search(key)}


def seed_runtime_library(lib: pathlib.Path, fake_mcp_path: pathlib.Path) -> None:
    """Seed skill + instruction + stdio MCP library. Must run before the first scan."""
    seed_skill(lib, "docker", "Docker skill")
    seed_instruction(lib, "python-rules", "Python rules")
    write_text(
        lib / "mcp" / "local-db" / "config.json",
        json.dumps(
            {
                "transport": "stdio",
                "command": "python3",
                "args": [str(fake_mcp_path)],
                "description": "Local DB",
            }
        ),
    )


def equip_project(
    ws,
    binary: str,
    targets: str,
    extension_relpath: str,
    failures: list[str],
) -> pathlib.Path:
    """Equip ws.proj with skill/instruction/MCP plus a symlinked OKF-shaped extension."""
    fake_mcp = ws.root / "fake_mcp.py"
    write_text(fake_mcp, FAKE_MCP_SERVER)
    seed_runtime_library(ws.lib, fake_mcp)

    scan = scan_library(ws, binary)
    expect(scan.returncode == 0, f"library scan succeeds: {scan.stdout}{scan.stderr}", failures)
    init = ws.run(binary, "init", "--targets", targets)
    expect(init.returncode == 0, f"init --targets {targets} succeeds: {init.stdout}{init.stderr}", failures)
    pick = ws.run(
        binary, "pick", "--no-sync", "skill:docker", "instruction:python-rules", "mcp:local-db"
    )
    expect(pick.returncode == 0, f"pick succeeds: {pick.stdout}{pick.stderr}", failures)
    extension = ws.proj / ".agents" / "skills" / "okf-bundle" / extension_relpath
    write_text(extension, EXTENSION_SOURCE)
    sync = ws.run(binary, "sync")
    expect(sync.returncode == 0, f"sync succeeds: {sync.stdout}{sync.stderr}", failures)
    return fake_mcp
