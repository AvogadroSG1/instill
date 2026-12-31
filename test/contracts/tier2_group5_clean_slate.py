#!/usr/bin/env python3
"""Tier 2 Group 5: clean-slate compatibility & collisions (instill-ahq.15).

Hermetic E2E against the real apm 1.0.2 binary. Pins fail-fast
diagnostics (retired marketplaces paths, broken local deps, legacy
Pi-only targets, retired prompt type), legacy catalog-header
tolerance, import-directory marker-only scanning, and extension
collision / adoption semantics.
"""

import json
import pathlib
import sys
import tempfile

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))

from _common import (  # noqa: E402
    PtySession,
    expect,
    find_apm_bin,
    make_workspace,
    scan_library,
    seed_skill,
    write_text,
)


def _manifest(ws, body):
    write_text(ws.proj / "apm.yml", body)


def check_preflight_marketplaces(binary, base, apm_bin, failures):
    ws = make_workspace(base, "preflight-marketplaces", apm_bin)
    _manifest(
        ws,
        "name: proj\n"
        'version: "0.1.0"\n'
        "targets: [claude]\n"
        "dependencies:\n"
        "  apm:\n"
        f"    - {ws.lib}/plugins/marketplaces/acme\n"
        "  mcp: []\n",
    )
    result = ws.run(binary, "sync")
    expect(result.returncode == 1, f"marketplaces dep sync rc=1 (got {result.returncode})", failures)
    expect("clean-slate pre-flight" in result.stderr and "retired marketplaces path" in result.stderr, "marketplaces dep fails with clean-slate diagnostic", failures)


def check_preflight_broken_local(binary, base, apm_bin, failures):
    ws = make_workspace(base, "preflight-broken", apm_bin)
    _manifest(
        ws,
        "name: proj\n"
        'version: "0.1.0"\n'
        "targets: [claude]\n"
        "dependencies:\n"
        "  apm:\n"
        f"    - {ws.lib}/skills/nonexistent\n"
        "  mcp: []\n",
    )
    result = ws.run(binary, "sync")
    expect(result.returncode == 1, f"broken local dep sync rc=1 (got {result.returncode})", failures)
    expect("clean-slate pre-flight" in result.stderr and "does not exist" in result.stderr, "broken local dep fails with clean-slate diagnostic", failures)


def check_preflight_legacy_pi_only(binary, base, apm_bin, failures):
    ws = make_workspace(base, "preflight-pi-only", apm_bin)
    (ws.proj / ".pi").mkdir()
    _manifest(
        ws,
        "name: proj\n"
        'version: "0.1.0"\n'
        "targets: [agent-skills]\n"
        "x-instill:\n"
        "  targets: [pi]\n"
        "dependencies:\n"
        "  apm: []\n"
        "  mcp: []\n",
    )
    result = ws.run(binary, "sync")
    expect(result.returncode == 1, f"legacy pi-only sync rc=1 (got {result.returncode})", failures)
    expect("legacy Pi-only targets require omp" in result.stderr, "legacy pi-only fails with omp requirement", failures)


def check_retired_prompt_type(binary, base, apm_bin, failures):
    ws = make_workspace(base, "retired-prompt", apm_bin)
    result = ws.run(binary, "pick", "--type", "prompt", "foo", input="")
    expect(result.returncode == 1, f"pick --type prompt rc=1 (got {result.returncode})", failures)
    expect("library type prompt has been retired" in result.stderr, "retired prompt type diagnostic", failures)


def check_legacy_catalog_header(binary, base, apm_bin, failures):
    ws = make_workspace(base, "legacy-header", apm_bin)
    write_text(
        ws.lib / "skills" / "catalog.csv",
        "name,category,path,description\nlegacy-skill,cat,skills/legacy-skill,Legacy desc\n",
    )
    _manifest(
        ws,
        "name: proj\n"
        'version: "0.1.0"\n'
        "targets: [claude]\n"
        "dependencies:\n"
        "  apm: []\n"
        "  mcp: []\n",
    )
    result = ws.run(binary, "status")
    expect(result.returncode == 0, f"legacy 4-col header status rc=0 (got {result.returncode}: {result.stderr})", failures)
    expect("available in library: skill legacy-skill" in result.stdout, "legacy header row is readable", failures)
    write_text(ws.lib / "skills" / "catalog.csv", "bogus,header\nx,y\n")
    result = ws.run(binary, "status")
    expect(result.returncode == 1, f"invalid header status rc=1 (got {result.returncode})", failures)
    expect("malformed catalog: invalid header" in result.stderr, "invalid header diagnostic", failures)


def check_import_directory(binary, base, apm_bin, failures):
    ws = make_workspace(base, "import-directory", apm_bin)
    src = ws.root / "src"
    write_text(src / "skills" / "alpha" / "SKILL.md", "---\nname: alpha\ndescription: Alpha skill\n---\n# alpha\n")
    write_text(src / "mcp" / "db" / "config.json", json.dumps({"transport": "stdio", "command": "db-tool", "description": "DB"}))
    write_text(src / "instructions" / "rules" / "INSTRUCTION.md", "---\nname: rules\ndescription: Rules\n---\n# rules\n")
    write_text(src / "nonmarker" / "README.txt", "ignore me\n")
    result = ws.run(binary, "import", "directory", str(src))
    expect(result.returncode == 0, f"import directory rc=0 (got {result.returncode}: {result.stderr})", failures)
    for rel in ("skills/catalog.csv", "mcp/catalog.csv", "instructions/catalog.csv"):
        expect((ws.lib / rel).is_file(), f"import writes {rel}", failures)
    expect((src / "skills" / "alpha" / "SKILL.md").is_file(), "import leaves source untouched", failures)
    expect(not (ws.lib / "nonmarker").exists(), "import skips non-marker directories", failures)


def check_collision_non_tty(binary, base, apm_bin, failures):
    ws = make_workspace(base, "collision-non-tty", apm_bin)
    seed_skill(ws.lib, "docker", "Docker skill")
    scan_library(ws, binary)
    _manifest(
        ws,
        "name: proj\n"
        'version: "0.1.0"\n'
        "targets: [pi]\n"
        "dependencies:\n"
        "  apm:\n"
        f"    - {ws.lib}/skills/docker\n"
        "  mcp: []\n",
    )
    write_text(ws.proj / ".agents" / "skills" / "new-bundle" / "extensions" / "new-bundle.ts", "// new\n")
    write_text(ws.proj / ".pi" / "extensions" / "new-bundle.ts", "unmanaged\n")
    result = ws.run(binary, "sync", input="")
    expect(result.returncode == 1, f"collision non-TTY sync rc=1 (got {result.returncode})", failures)
    expect(
        "extension destinations already exist and are not managed by instill: .pi/extensions/new-bundle.ts" in result.stderr,
        "collision diagnostic names destination",
        failures,
    )
    expect((ws.proj / ".pi" / "extensions" / "new-bundle.ts").read_text() == "unmanaged\n", "collision leaves unmanaged file untouched", failures)


def check_collision_pty_decline(binary, base, apm_bin, failures):
    ws = make_workspace(base, "collision-pty", apm_bin)
    seed_skill(ws.lib, "docker", "Docker skill")
    scan_library(ws, binary)
    _manifest(
        ws,
        "name: proj\n"
        'version: "0.1.0"\n'
        "targets: [pi]\n"
        "dependencies:\n"
        "  apm:\n"
        f"    - {ws.lib}/skills/docker\n"
        "  mcp: []\n",
    )
    write_text(ws.proj / ".agents" / "skills" / "new-bundle" / "extensions" / "new-bundle.ts", "// new\n")
    write_text(ws.proj / ".pi" / "extensions" / "new-bundle.ts", "unmanaged\n")
    session = PtySession([binary, "sync"], ws.proj, ws.env())
    expect(session.wait_for("Replace the colliding destinations"), "collision PTY prompts for replacement", failures)
    session.send(b"n\n")
    rc, text = session.finish()
    expect(rc == 1, f"collision PTY decline rc=1 (got {rc})", failures)
    expect("aborted; extension destinations already exist" in text, "collision PTY decline aborts", failures)
    expect((ws.proj / ".pi" / "extensions" / "new-bundle.ts").read_text() == "unmanaged\n", "collision PTY decline leaves file untouched", failures)


def check_adoption(binary, base, apm_bin, failures):
    ws = make_workspace(base, "adoption", apm_bin)
    seed_skill(ws.lib, "docker", "Docker skill")
    scan_library(ws, binary)
    _manifest(
        ws,
        "name: proj\n"
        'version: "0.1.0"\n'
        "targets: [pi]\n"
        "dependencies:\n"
        "  apm:\n"
        f"    - {ws.lib}/skills/docker\n"
        "  mcp: []\n",
    )
    write_text(ws.proj / ".agents" / "skills" / "new-bundle" / "extensions" / "new-bundle.ts", "// new\n")
    dest = ws.proj / ".pi" / "extensions" / "new-bundle.ts"
    dest.parent.mkdir(parents=True, exist_ok=True)
    dest.symlink_to("../../.agents/skills/new-bundle/extensions/new-bundle.ts")
    result = ws.run(binary, "sync")
    expect(result.returncode == 0, f"adoption sync rc=0 (got {result.returncode}: {result.stderr})", failures)
    expect("adopted existing symlink: .pi/extensions/new-bundle.ts" in result.stdout, "correct pre-placed symlink is adopted", failures)


def check_mcp_adapter_preserved(binary, base, apm_bin, failures):
    ws = make_workspace(base, "mcp-adapter", apm_bin)
    seed_skill(ws.lib, "docker", "Docker skill")
    scan_library(ws, binary)
    _manifest(
        ws,
        "name: proj\n"
        'version: "0.1.0"\n'
        "targets: [pi]\n"
        "dependencies:\n"
        "  apm:\n"
        f"    - {ws.lib}/skills/docker\n"
        "  mcp:\n"
        "    - name: local-db\n"
        "      transport: stdio\n"
        "      registry: false\n"
        "      command: sqlite-mcp\n",
    )
    adapter = ws.proj / ".pi" / "mcp-adapter.json"
    write_text(adapter, '{"sentinel":"adapter"}')
    result = ws.run(binary, "sync")
    expect(result.returncode == 0, f"mcp-adapter sync rc=0 (got {result.returncode}: {result.stderr})", failures)
    expect(adapter.read_text() == '{"sentinel":"adapter"}', "sync leaves .pi/mcp-adapter.json untouched", failures)
    expect("legacy .pi/mcp-adapter.json found" in result.stdout + result.stderr, "sync warns about legacy mcp-adapter.json", failures)


def main() -> int:
    binary = sys.argv[1]
    apm_bin = find_apm_bin((1, 0, 2))
    base = pathlib.Path(tempfile.mkdtemp(prefix="instill-ahq15-group5-"))
    failures: list[str] = []
    check_preflight_marketplaces(binary, base, apm_bin, failures)
    check_preflight_broken_local(binary, base, apm_bin, failures)
    check_preflight_legacy_pi_only(binary, base, apm_bin, failures)
    check_retired_prompt_type(binary, base, apm_bin, failures)
    check_legacy_catalog_header(binary, base, apm_bin, failures)
    check_import_directory(binary, base, apm_bin, failures)
    check_collision_non_tty(binary, base, apm_bin, failures)
    check_collision_pty_decline(binary, base, apm_bin, failures)
    check_adoption(binary, base, apm_bin, failures)
    check_mcp_adapter_preserved(binary, base, apm_bin, failures)
    if failures:
        print(f"{len(failures)} Group 5 check(s) failed")
        return 1
    print("Group 5: all checks passed")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
