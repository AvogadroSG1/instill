#!/usr/bin/env python3
"""Tier 3 Pi runtime smoke (instill-ahq.16): real `pi mcp list --json` + load.

Equips an isolated-HOME project with a skill, an instruction compiled to
AGENTS.md, an APM-owned `.pi/mcp.json`, and a symlinked OKF-shaped extension
routed via `extensions/**`. Pre-seeds `trust.json` inside the isolated
`PI_CODING_AGENT_DIR` (pi 1.12.0 format: `{<canonical project path>: true}`),
then verifies `pi mcp list --json` connects the Instill-managed server and
that a headless `pi --mode json --print` run loads the symlinked extension
with no extension errors and no API key or LLM call.
"""

import json
import pathlib
import shutil
import subprocess
import sys
import tempfile

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent.parent / "contracts"))

from _common import expect, find_apm_bin, make_workspace  # noqa: E402
from _runtime_common import (  # noqa: E402
    HarnessError,
    equip_project,
    find_harness_bin,
    scrub_env,
)


def main() -> int:
    binary = sys.argv[1]
    try:
        pi_bin = find_harness_bin("pi", (1, 10, 0), "PI_BIN")
    except HarnessError as error:
        print(str(error), file=sys.stderr)
        return 2
    apm_bin = find_apm_bin((1, 0, 2))
    base = pathlib.Path(tempfile.mkdtemp(prefix="instill-ahq16-pi-"))
    failures: list[str] = []
    try:
        ws = make_workspace(base, "pi", apm_bin)
        equip_project(ws, binary, "pi", "extensions/okf-bundle.ts", failures)
        expect((ws.proj / ".pi" / "extensions" / "okf-bundle.ts").is_symlink(),
               "pi extension is a symlink under .pi/extensions", failures)
        expect((ws.proj / ".pi" / "mcp.json").is_file(), ".pi/mcp.json exists", failures)
        expect((ws.proj / "AGENTS.md").is_file(), "AGENTS.md exists", failures)

        agent_dir = ws.root / "agent"
        agent_dir.mkdir(parents=True, exist_ok=True)
        (agent_dir / "trust.json").write_text(
            json.dumps({str(ws.proj.resolve()): True}, indent=2) + "\n"
        )
        env = scrub_env(ws.env({"PI_CODING_AGENT_DIR": str(agent_dir)}))

        listing = subprocess.run(
            [pi_bin, "mcp", "list", "--json"],
            cwd=ws.proj,
            env=env,
            capture_output=True,
            text=True,
            timeout=120,
        )
        expect(listing.returncode == 0, f"pi mcp list --json exits 0 (got {listing.returncode})", failures)
        try:
            payload = json.loads(listing.stdout)
        except json.JSONDecodeError:
            expect(False, f"pi mcp list --json emits JSON: {listing.stdout!r}", failures)
            payload = {}
        servers = payload.get("servers", [])
        local_db = next((s for s in servers if s.get("name") == "local-db"), None)
        expect(local_db is not None, "pi mcp list --json lists local-db", failures)
        if local_db:
            expect(local_db.get("state") == "connected",
                   f"local-db is connected (got {local_db.get('state')!r})", failures)
            expect("fake_db_query" in local_db.get("tools", []),
                   "local-db exposes the fake_db_query tool", failures)
        expect(payload.get("errors") == [], f"pi mcp list --json reports no errors: {payload.get('errors')}", failures)

        # Headless extension discovery: pi loads project extensions at startup
        # and reports load failures on stderr; with no API key it exits 1
        # before any LLM call, which is the expected zero-key outcome.
        probe = subprocess.run(
            [pi_bin, "--mode", "json", "--print", "--no-session", "hi"],
            cwd=ws.proj,
            env=env,
            capture_output=True,
            text=True,
            timeout=120,
        )
        expect("Failed to load extension" not in probe.stderr,
               f"symlinked extension loads without errors: {probe.stderr!r}", failures)
        expect('"type":"session"' in probe.stdout,
               "headless pi run reaches session startup", failures)
    finally:
        shutil.rmtree(base, ignore_errors=True)
    if failures:
        print(f"{len(failures)} Pi smoke check(s) failed")
        return 1
    print("Pi smoke: all checks passed")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
