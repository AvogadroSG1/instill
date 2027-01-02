#!/usr/bin/env python3
"""Executable E2E contract for instill-ahq.14 Tier 2 Group 1.

First use against a real APM >= 1.0.2: no-library failure, first pick of all
four library types, interactive pick --overwrite, first-pick rollback when
APM install fails, and the `status --portable` gate.

RED contract: the harness and assertions are the deliverable; the binary
behavior they pin is already implemented by pieces .1-.13. The contract goes
green once the CI wiring (APM 1.0.2 pin + `mise run contracts`) lands.
"""

import json
import os
import pathlib
import shutil
import subprocess
import sys
import tempfile

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
from _common import (  # noqa: E402
    expect,
    failing_apm_shim,
    find_apm_bin,
    make_workspace,
    path_with_apm,
    read_csv_rows,
    scan_library,
    seed_instruction,
    seed_mcp_stdio,
    seed_plugin,
    seed_skill,
    snapshot_tree,
    write_text,
)


def seed_four_type_library(lib: pathlib.Path) -> None:
    seed_skill(lib, "docker", "Docker skill")
    seed_plugin(lib, "local-scoped", "Local scoped plugin")
    seed_mcp_stdio(lib, "local-db", "sqlite-mcp", "Local database MCP")
    seed_instruction(lib, "python-rules", "Python rules")


def check_no_library(binary: str, base: pathlib.Path, apm_bin: str, failures: list[str]) -> None:
    ws = make_workspace(base, "no-library", apm_bin)
    env = ws.env()
    del env["INSTILL_LIBRARY_PATH"]
    # No config file in the isolated HOME: library resolution must fail
    # non-zero and write nothing into the project.
    before = snapshot_tree(ws.proj)
    result = subprocess.run(
        [binary, "pick", "skill:docker"],
        cwd=ws.proj,
        env=env,
        capture_output=True,
        text=True,
        timeout=60,
    )
    expect(result.returncode != 0, f"no-library pick exits non-zero (got {result.returncode})", failures)
    expect("no library" in (result.stdout + result.stderr).lower(), "no-library pick explains missing library", failures)
    expect(snapshot_tree(ws.proj) == before, "no-library pick writes nothing", failures)


def check_named_pick_four_types(binary: str, base: pathlib.Path, apm_bin: str, failures: list[str]) -> None:
    ws = make_workspace(base, "named-pick", apm_bin)
    seed_four_type_library(ws.lib)
    scan = scan_library(ws, binary)
    expect(scan.returncode == 0, f"library scan succeeds: {scan.stdout}{scan.stderr}", failures)
    expect((ws.lib / "skills" / "catalog.csv").is_file(), "scan writes skills catalog", failures)
    expect((ws.lib / "plugins" / "catalog.csv").is_file(), "scan writes plugins catalog", failures)
    expect((ws.lib / "mcp" / "catalog.csv").is_file(), "scan writes mcp catalog", failures)
    expect((ws.lib / "instructions" / "catalog.csv").is_file(), "scan writes instructions catalog", failures)

    result = ws.run(
        binary,
        "pick",
        "--targets",
        "claude",
        "skill:docker",
        "plugin:local-scoped",
        "mcp:local-db",
        "instruction:python-rules",
    )
    expect(result.returncode == 0, f"named pick of all four types succeeds: {result.stdout}{result.stderr}", failures)
    manifest = ws.proj / "apm.yml"
    expect(manifest.is_file(), "named pick writes apm.yml", failures)
    if manifest.is_file():
        text = manifest.read_text()
        expect("claude" in text, "apm.yml records the claude target", failures)
        expect(str(ws.lib / "skills" / "docker") in text, "apm.yml pins the local skill by absolute path", failures)
        expect("local-db" in text, "apm.yml declares the MCP server", failures)
        expect("registry: false" in text, "apm.yml marks the local MCP registry: false", failures)
    expect(
        (ws.proj / ".apm" / "instructions" / "python-rules.instructions.md").is_file(),
        "named pick writes the instruction copy",
        failures,
    )
    expect((ws.proj / "apm.lock.yaml").is_file(), "named pick generates apm.lock.yaml", failures)
    expect((ws.proj / "apm_modules").is_dir(), "named pick installs apm_modules", failures)


def check_overwrite_pty(binary: str, base: pathlib.Path, apm_bin: str, failures: list[str]) -> None:
    from _common import PtySession

    ws = make_workspace(base, "overwrite", apm_bin)
    seed_four_type_library(ws.lib)
    expect(scan_library(ws, binary).returncode == 0, "overwrite fixture scan succeeds", failures)
    first = ws.run(
        binary,
        "pick",
        "--targets",
        "claude",
        "skill:docker",
        "plugin:local-scoped",
        "mcp:local-db",
        "instruction:python-rules",
    )
    expect(first.returncode == 0, f"overwrite fixture first pick succeeds: {first.stdout}{first.stderr}", failures)
    # A sentinel outside every managed wipe path must survive; one inside
    # a managed dir (.claude/skills is listed in the review) must be wiped.
    sentinel = ws.proj / ".claude" / "keep-me.txt"
    write_text(sentinel, "keep me\n")
    managed = ws.proj / ".claude" / "skills" / "keep-me.txt"
    write_text(managed, "managed\n")

    session = PtySession([binary, "pick", "--overwrite"], ws.proj, ws.env(), timeout=60)
    expect(session.wait_for("Pick library type"), "overwrite shows the type menu", failures)
    session.send(b"\r")
    expect(session.wait_for("Select skills"), "overwrite opens the skills pane", failures)
    session.send(b" ")
    session._pump(0.6)
    session.send(b"\r")
    expect(session.wait_for("Pick library type"), "overwrite returns to the type menu", failures)
    session.send(b"a")
    expect(session.wait_for("Type overwrite and press Enter to apply"), "overwrite shows the confirmation review", failures)
    session.send(b"overwrite\r")
    rc, _text = session.finish()
    expect(rc == 0, f"overwrite applies (rc={rc})", failures)
    manifest = (ws.proj / "apm.yml").read_text()
    expect("docker" not in manifest, "overwrite drops the deselected skill", failures)
    expect("local-scoped" in manifest, "overwrite keeps the selected plugin", failures)
    expect(sentinel.is_file() and sentinel.read_text() == "keep me\n", "overwrite preserves unmanaged files", failures)
    expect(not managed.exists(), "overwrite wipes files inside managed wipe paths", failures)


def check_overwrite_pi_omp_preservation(binary: str, base: pathlib.Path, apm_bin: str, failures: list[str]) -> None:
    from _common import PtySession

    # 1. Claude-only overwrite must never touch undeclared .omp/mcp.json or .pi/mcp.json
    ws_claude = make_workspace(base, "overwrite-claude-isolated", apm_bin)
    seed_four_type_library(ws_claude.lib)
    expect(scan_library(ws_claude, binary).returncode == 0, "claude-iso scan succeeds", failures)
    expect(
        ws_claude.run(binary, "pick", "--targets", "claude", "skill:docker").returncode == 0,
        "claude-iso initial pick succeeds",
        failures,
    )
    write_text(ws_claude.proj / ".omp" / "mcp.json", '{"mcpServers":{"hand":{"command":"echo"}}}\n')
    write_text(ws_claude.proj / ".pi" / "mcp.json", '{"mcpServers":{"hand-pi":{"command":"echo"}}}\n')
    sess_c = PtySession([binary, "pick", "--overwrite"], ws_claude.proj, ws_claude.env(), timeout=60)
    expect(sess_c.wait_for("Pick library type"), "claude-iso overwrite opens menu", failures)
    sess_c.send(b"a")
    expect(sess_c.wait_for("Type overwrite and press Enter to apply"), "claude-iso overwrite shows review", failures)
    sess_c.send(b"overwrite\r")
    rc_c, text_c = sess_c.finish()
    expect(rc_c == 0, f"claude-iso overwrite applies (rc={rc_c}: {text_c})", failures)
    expect(
        (ws_claude.proj / ".omp" / "mcp.json").is_file(),
        "claude-only overwrite preserves undeclared .omp/mcp.json",
        failures,
    )
    expect(
        (ws_claude.proj / ".pi" / "mcp.json").is_file(),
        "claude-only overwrite preserves undeclared .pi/mcp.json",
        failures,
    )

    # 2. Mixed [omp, pi] overwrite preserves native pi target, hand-managed .omp/mcp.json keys/servers,
    #    legacy .pi/mcp-adapter.json, unledgered .omp/.instill-hooks.json, and add-hooks instill-sync.ts
    #    (passing subsequent sync --frozen), while rendering dropped unmanaged apm.yml deps in preview.
    ws = make_workspace(base, "overwrite-pi-omp", apm_bin)
    seed_four_type_library(ws.lib)
    expect(scan_library(ws, binary).returncode == 0, "pi-omp scan succeeds", failures)
    expect(ws.run(binary, "init", "--targets", "omp,pi").returncode == 0, "pi-omp init succeeds", failures)
    init_res = ws.run(binary, "pick", "skill:docker", "mcp:local-db")
    expect(init_res.returncode == 0, f"pi-omp initial pick succeeds: {init_res.stdout}{init_res.stderr}", failures)

    # Add managed add-hooks extensions via PTY
    ah_sess = PtySession([binary, "add-hooks"], ws.proj, ws.env(), timeout=30)
    ah_rc, ah_text = ah_sess.finish()
    expect(ah_rc == 0, f"pi-omp add-hooks succeeds (rc={ah_rc}: {ah_text})", failures)

    # Add hand-managed server + top-level keys to .omp/mcp.json, unledgered hook index, and legacy .pi/mcp-adapter.json
    omp_mcp_path = ws.proj / ".omp" / "mcp.json"
    omp_mcp_data = json.loads(omp_mcp_path.read_text())
    omp_mcp_data["$schema"] = "https://example.invalid/omp-mcp.schema.json"
    omp_mcp_data["disabledServers"] = ["keep-disabled"]
    omp_mcp_data.setdefault("mcpServers", {})["hand-server"] = {"command": "echo", "args": ["hi"]}
    write_text(omp_mcp_path, json.dumps(omp_mcp_data, indent=2) + "\n")
    write_text(ws.proj / ".pi" / "mcp-adapter.json", '{"legacy":true}\n')
    write_text(ws.proj / ".omp" / ".instill-hooks.json", '{"unledgered":true}\n')

    # Add an unmanaged local skill inside project to apm.yml so overwrite drops it and previews that drop
    write_text(ws.proj / "local-unmanaged" / "SKILL.md", "---\nname: local-unmanaged\ndescription: Unmanaged\n---\n")
    manifest_text = (ws.proj / "apm.yml").read_text()
    manifest_text = manifest_text.replace("  apm:\n", "  apm:\n    - ./local-unmanaged\n", 1)
    write_text(ws.proj / "apm.yml", manifest_text)

    sess = PtySession([binary, "pick", "--overwrite"], ws.proj, ws.env(), timeout=60)
    expect(sess.wait_for("Pick library type"), "pi-omp overwrite opens menu", failures)
    sess.send(b"a")
    expect(sess.wait_for("Type overwrite and press Enter to apply"), "pi-omp overwrite shows review", failures)
    preview_text = sess.text()
    expect(
        "./local-unmanaged" in preview_text,
        f"overwrite preview lists dropped unmanaged apm.yml entry (got:\n{preview_text})",
        failures,
    )
    sess.send(b"overwrite\r")
    rc, text = sess.finish()
    expect(rc == 0, f"pi-omp overwrite applies (rc={rc}: {text})", failures)

    after_manifest = (ws.proj / "apm.yml").read_text()
    expect("- pi" in after_manifest, f"native pi target survives overwrite in apm.yml (got:\n{after_manifest})", failures)
    expect("- omp" in after_manifest, f"omp x-instill target survives overwrite in apm.yml (got:\n{after_manifest})", failures)

    after_omp_mcp = json.loads(omp_mcp_path.read_text()) if omp_mcp_path.is_file() else {}
    expect(
        "hand-server" in after_omp_mcp.get("mcpServers", {}),
        f"hand-managed .omp/mcp.json server survives overwrite (got {after_omp_mcp!r})",
        failures,
    )
    expect(
        after_omp_mcp.get("disabledServers") == ["keep-disabled"],
        f"hand-managed .omp/mcp.json top-level keys survive overwrite (got {after_omp_mcp!r})",
        failures,
    )
    expect((ws.proj / ".pi" / "mcp-adapter.json").is_file(), "legacy .pi/mcp-adapter.json survives overwrite", failures)
    expect((ws.proj / ".omp" / ".instill-hooks.json").is_file(), "unledgered .omp/.instill-hooks.json survives overwrite", failures)
    expect((ws.proj / ".pi" / "extensions" / "instill-sync.ts").is_file(), "pi instill-sync.ts survives overwrite", failures)
    expect((ws.proj / ".omp" / "extensions" / "instill-sync.ts").is_file(), "omp instill-sync.ts survives overwrite", failures)

    frozen = ws.run(binary, "sync", "--frozen")
    expect(
        frozen.returncode == 0,
        f"sync --frozen passes after pi+omp overwrite (got {frozen.returncode}: {frozen.stdout}{frozen.stderr})",
        failures,
    )

def check_incremental_alias_pty(binary: str, base: pathlib.Path, apm_bin: str, failures: list[str]) -> None:
    from _common import PtySession

    ws = make_workspace(base, "incremental-alias", apm_bin)
    seed_skill(ws.lib, "docker", "Docker skill")
    seed_mcp_stdio(ws.lib, "local-db", "sqlite-mcp", "Local database MCP")
    expect(scan_library(ws, binary).returncode == 0, "incremental fixture scan succeeds", failures)
    manifest = ws.proj / "apm.yml"
    write_text(manifest, """name: project
version: 0.1.0
targets: [claude]
x-server: &existing
  name: local-db
  transport: stdio
  command: sqlite-mcp
dependencies:
  apm: []
  mcp: [*existing]
""")
    env = ws.env()
    env["PATH"] = str(failing_apm_shim(ws.root / "shim")) + os.pathsep + env["PATH"]
    session = PtySession([binary, "pick", "--no-sync"], ws.proj, env)
    expect(session.wait_for("Pick library type"), "incremental picker opens", failures)
    session.send(b"\r")
    expect(session.wait_for("Select skills"), "incremental picker opens skills", failures)
    session.send(b" ")
    session._pump(0.2)
    session.send(b"\r")
    session._pump(0.2)
    session.send(b"a")
    expect(session.wait_for("+ skill:docker"), "review shows the unrelated skill addition", failures)
    session.send(b"\r")
    rc, text = session.finish()
    expect(rc == 0, f"interactive --no-sync keeps the MCP alias (rc={rc}): {text[-300:]}", failures)
    result = manifest.read_text()
    expect("docker" in result and "*existing" in result and "registry:" not in result,
           "only the staged skill changes; the aliased MCP remains untouched", failures)

    # Confirming a review with no changes must not even require APM on PATH.
    env["PATH"] = str(ws.root / "empty-path")
    before = snapshot_tree(ws.proj)
    session = PtySession([binary, "pick"], ws.proj, env, timeout=8)
    expect(session.wait_for("Pick library type", timeout=2), "unchanged picker opens offline", failures)
    if session.proc.poll() is None:
        session.send(b"a")
        expect(session.wait_for("No staged changes"), "unchanged review is empty", failures)
        session.send(b"\r")
    rc, _ = session.finish()
    expect(rc == 0 and snapshot_tree(ws.proj) == before,
           "unchanged Apply needs no APM and preserves the project", failures)


def check_first_pick_rollback(binary: str, base: pathlib.Path, apm_bin: str, failures: list[str]) -> None:
    ws = make_workspace(base, "rollback", apm_bin)
    seed_skill(ws.lib, "docker", "Docker skill")
    expect(scan_library(ws, binary).returncode == 0, "rollback fixture scan succeeds", failures)
    write_text(ws.proj / "apm.lock.yaml", "sentinel-lock\n")
    shim = failing_apm_shim(ws.root / "shim")
    env = ws.env()
    env["PATH"] = str(shim) + os.pathsep + path_with_apm(apm_bin, env.get("PATH", ""))
    result = subprocess.run(
        [binary, "pick", "--targets", "claude", "skill:docker"],
        cwd=ws.proj,
        env=env,
        capture_output=True,
        text=True,
        timeout=60,
    )
    expect(result.returncode != 0, f"first pick with failing APM exits non-zero (got {result.returncode})", failures)
    expect(not (ws.proj / "apm.yml").exists(), "failed first pick removes the newly created apm.yml", failures)
    expect(
        (ws.proj / "apm.lock.yaml").read_text() == "sentinel-lock\n",
        "failed first pick preserves the pre-existing apm.lock.yaml",
        failures,
    )


def check_portable_gate(binary: str, base: pathlib.Path, apm_bin: str, failures: list[str]) -> None:
    ws = make_workspace(base, "portable", apm_bin)
    write_text(
        ws.proj / "apm.yml",
        'name: proj\nversion: "0.1.0"\ntargets:\n  - claude\ndependencies:\n  apm:\n    - git: example/docker\n  mcp: []\n',
    )
    ok = ws.run(binary, "status", "--portable")
    expect(ok.returncode == 0, f"portable gate passes a private Git dependency: {ok.stdout}{ok.stderr}", failures)
    expect("## Library vs. manifest" in ok.stdout, "portable status prints the grouped sections", failures)

    write_text(
        ws.proj / "apm.yml",
        'name: proj\nversion: "0.1.0"\ntargets:\n  - claude\ndependencies:\n  apm:\n    - /abs/path/skill\n  mcp: []\n',
    )
    bad = ws.run(binary, "status", "--portable")
    expect(bad.returncode != 0, f"portable gate rejects an absolute local dependency (got {bad.returncode})", failures)


def main() -> None:
    binary = sys.argv[1]
    apm_bin = find_apm_bin((1, 0, 2))
    base = pathlib.Path(tempfile.mkdtemp(prefix="instill-ahq14-group1-"))
    failures: list[str] = []
    try:
        check_no_library(binary, base, apm_bin, failures)
        check_named_pick_four_types(binary, base, apm_bin, failures)
        check_overwrite_pty(binary, base, apm_bin, failures)
        check_overwrite_pi_omp_preservation(binary, base, apm_bin, failures)
        check_incremental_alias_pty(binary, base, apm_bin, failures)
        check_first_pick_rollback(binary, base, apm_bin, failures)
        check_portable_gate(binary, base, apm_bin, failures)
    finally:
        shutil.rmtree(base, ignore_errors=True)
    sys.exit(1 if failures else 0)


if __name__ == "__main__":
    main()
