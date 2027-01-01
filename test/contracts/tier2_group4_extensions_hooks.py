#!/usr/bin/env python3
"""Tier 2 Group 4: extension symlinks, declarative hook index, add-hooks.

Hermetic E2E against the real apm 1.0.2 binary. Bundles are seeded
directly under .agents/skills/<name>/ (discovery needs no APM install).
A bundle shipping a native TS/JS extension suppresses its declarative
hooks; JSON-only bundles produce a byte-identical .instill-hooks.json in
.pi/ and .omp/. add-hooks is TTY-only and writes regular files, never
touching .claude/settings.json.
"""

import json
import pathlib
import shutil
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


def _manifest(ws, targets="pi", omp=False):
    extra = "x-instill:\n  targets: [omp]\n" if omp else ""
    write_text(
        ws.proj / "apm.yml",
        "name: proj\n"
        'version: "0.1.0"\n'
        f"targets: [{targets}]\n"
        f"{extra}"
        "dependencies:\n"
        "  apm:\n"
        f"    - {ws.lib}/skills/docker\n"
        "  mcp: []\n",
    )


def _seed_bundle(ws, name, files):
    for rel, content in files.items():
        write_text(ws.proj / ".agents" / "skills" / name / rel, content)


def check_bundle_symlink_suppression(binary, base, apm_bin, failures):
    ws = make_workspace(base, "bundle-suppression", apm_bin)
    seed_skill(ws.lib, "docker", "Docker skill")
    scan_library(ws, binary)
    _manifest(ws, targets="pi", omp=True)
    _seed_bundle(
        ws,
        "okf-bundle",
        {
            "SKILL.md": "---\nname: okf-bundle\ndescription: OKF bundle\n---\n# okf-bundle\n",
            "extensions/okf-bundle.ts": "// bundle extension\n",
            "hooks/hooks.json": json.dumps(
                {"hooks": {"PreToolUse": [{"type": "command", "command": "echo pre", "matcher": "Bash", "timeout": 5}]}}
            ),
        },
    )
    result = ws.run(binary, "sync")
    expect(result.returncode == 0, f"bundle sync rc=0 (got {result.returncode}: {result.stderr})", failures)
    link = ws.proj / ".pi" / "extensions" / "okf-bundle.ts"
    expect(link.is_symlink(), "native bundle extension is a symlink", failures)
    if link.is_symlink():
        expect(
            link.readlink().as_posix() == "../../.agents/skills/okf-bundle/extensions/okf-bundle.ts",
            "bundle symlink target is project-relative",
            failures,
        )
    ledger = json.loads((ws.proj / ".pi" / ".instill-extensions.json").read_text())
    expect(
        ledger.get("entries") == [{"path": ".pi/extensions/okf-bundle.ts", "target": ".agents/skills/okf-bundle/extensions/okf-bundle.ts"}],
        "bundle ledger records path+target",
        failures,
    )
    expect((ws.proj / ".omp" / "extensions" / "okf-bundle.ts").is_symlink(), "generic OKF bundle extension also wires to .omp/extensions/", failures)
    expect(not (ws.proj / ".pi" / ".instill-hooks.json").exists(), "native bundle suppresses hook index in .pi/", failures)
    expect(not (ws.proj / ".omp" / ".instill-hooks.json").exists(), "native bundle suppresses hook index in .omp/", failures)
    result = ws.run(binary, "sync", "--frozen")
    expect(result.returncode == 0, f"bundle frozen sync rc=0 (got {result.returncode}: {result.stderr})", failures)


def check_hook_index(binary, base, apm_bin, failures):
    ws = make_workspace(base, "hook-index", apm_bin)
    seed_skill(ws.lib, "docker", "Docker skill")
    scan_library(ws, binary)
    _manifest(ws, targets="pi", omp=True)
    _seed_bundle(
        ws,
        "hook-pkg",
        {
            "hooks/hooks.json": json.dumps(
                {
                    "hooks": {
                        "PreToolUse": [
                            {"type": "command", "command": "echo pre", "matcher": "Bash", "timeout": 5},
                            {"type": "prompt", "command": "echo prompt"},
                        ],
                        "Stop": [{"type": "command", "command": "echo stop"}],
                        "BogusEvent": [{"type": "command", "command": "echo bogus"}],
                    }
                }
            ),
        },
    )
    result = ws.run(binary, "sync")
    expect(result.returncode == 0, f"hook-index sync rc=0 (got {result.returncode}: {result.stderr})", failures)
    expect('skipping hook for unmapped event "BogusEvent"' in result.stdout, "unmapped event diagnostic on stdout", failures)
    expect('skipping hook type "prompt"' in result.stdout, "non-command hook diagnostic on stdout", failures)
    expect("warning: hooks indexed without pi-omp-hooks-bridge wired" in result.stdout, "missing-bridge warning on stdout", failures)
    pi_index = ws.proj / ".pi" / ".instill-hooks.json"
    omp_index = ws.proj / ".omp" / ".instill-hooks.json"
    expect(pi_index.is_file() and omp_index.is_file(), "hook index written to both harnesses", failures)
    if pi_index.is_file() and omp_index.is_file():
        expect(pi_index.read_bytes() == omp_index.read_bytes(), "hook index byte-identical across harnesses", failures)
        doc = json.loads(pi_index.read_text())
        expect(doc.get("version") == 1, "hook index version 1", failures)
        hooks = doc.get("hooks", [])
        expect(len(hooks) == 2, "hook index keeps only bridged command hooks", failures)
        if len(hooks) == 2:
            expect(
                hooks[0].get("package") == "hook-pkg" and hooks[0].get("event") == "PreToolUse" and hooks[0].get("command") == "echo pre",
                "hook index entry carries package/event/command",
                failures,
            )
            expect(hooks[0].get("matcher") == "Bash" and hooks[0].get("timeout") == 5, "hook index preserves matcher+timeout", failures)
            expect(hooks[1].get("event") == "Stop", "hook index sorted by event", failures)
    result = ws.run(binary, "sync", "--frozen")
    expect(result.returncode == 0, f"hook-index frozen sync rc=0 (got {result.returncode}: {result.stderr})", failures)


def check_bridge_suppresses_warning(binary, base, apm_bin, failures):
    ws = make_workspace(base, "bridge", apm_bin)
    seed_skill(ws.lib, "docker", "Docker skill")
    scan_library(ws, binary)
    _manifest(ws)
    _seed_bundle(
        ws,
        "hook-pkg",
        {"hooks/hooks.json": json.dumps({"hooks": {"PreToolUse": [{"type": "command", "command": "echo pre"}]}})},
    )
    _seed_bundle(
        ws,
        "pi-omp-hooks-bridge",
        {"extensions/bridge.ts": "// bridge\n"},
    )
    result = ws.run(binary, "sync")
    expect(result.returncode == 0, f"bridge sync rc=0 (got {result.returncode}: {result.stderr})", failures)
    expect("pi-omp-hooks-bridge wired" not in result.stdout, "bridge bundle suppresses missing-bridge warning", failures)
    expect((ws.proj / ".pi" / "extensions" / "bridge.ts").is_symlink(), "bridge extension is symlinked", failures)
    expect((ws.proj / ".pi" / ".instill-hooks.json").is_file(), "JSON-only package hooks still indexed with bridge present", failures)


def check_omp_extension_routing(binary, base, apm_bin, failures):
    ws = make_workspace(base, "omp-routing", apm_bin)
    seed_skill(ws.lib, "docker", "Docker skill")
    scan_library(ws, binary)
    _manifest(ws, targets="pi", omp=True)
    _seed_bundle(ws, "omp-bundle", {"omp/extensions/omp-only.ts": "// omp only\n"})
    result = ws.run(binary, "sync")
    expect(result.returncode == 0, f"omp routing sync rc=0 (got {result.returncode}: {result.stderr})", failures)
    link = ws.proj / ".omp" / "extensions" / "omp-only.ts"
    expect(link.is_symlink(), "omp/extensions/** routes to .omp/extensions", failures)
    if link.is_symlink():
        expect(
            link.readlink().as_posix() == "../../.agents/skills/omp-bundle/omp/extensions/omp-only.ts",
            "omp symlink target is project-relative",
            failures,
        )
    expect(not (ws.proj / ".pi" / "extensions" / "omp-only.ts").exists(), "omp/extensions/** does not leak into .pi/", failures)


def check_prune(binary, base, apm_bin, failures):
    ws = make_workspace(base, "prune", apm_bin)
    seed_skill(ws.lib, "docker", "Docker skill")
    scan_library(ws, binary)
    _manifest(ws)
    _seed_bundle(ws, "okf-bundle", {"extensions/okf-bundle.ts": "// bundle\n"})
    result = ws.run(binary, "sync")
    expect(result.returncode == 0, f"prune setup sync rc=0 (got {result.returncode}: {result.stderr})", failures)
    expect((ws.proj / ".pi" / "extensions" / "okf-bundle.ts").is_symlink(), "prune setup: symlink exists", failures)
    shutil.rmtree(ws.proj / ".agents" / "skills" / "okf-bundle")
    result = ws.run(binary, "sync")
    expect(result.returncode == 0, f"prune sync rc=0 (got {result.returncode}: {result.stderr})", failures)
    expect(not (ws.proj / ".pi" / "extensions" / "okf-bundle.ts").exists(), "prune removes stale symlink", failures)
    expect(not (ws.proj / ".pi" / ".instill-extensions.json").exists(), "prune deletes empty ledger", failures)


def check_add_hooks_pty(binary, base, apm_bin, failures):
    ws = make_workspace(base, "add-hooks", apm_bin)
    seed_skill(ws.lib, "docker", "Docker skill")
    scan_library(ws, binary)
    ws.run(binary, "init", "--targets", "omp,pi")
    write_text(ws.proj / ".claude" / "settings.json", '{"sentinel":"keep"}')
    session = PtySession([binary, "add-hooks"], ws.proj, ws.env())
    rc, text = session.finish()
    expect(rc == 0, f"add-hooks PTY rc=0 (got {rc}: {text})", failures)
    expect("added instill-sync extension: .pi/extensions/instill-sync.ts" in text, "add-hooks reports pi extension", failures)
    expect("added instill-sync extension: .omp/extensions/instill-sync.ts" in text, "add-hooks reports omp extension", failures)
    pi_file = ws.proj / ".pi" / "extensions" / "instill-sync.ts"
    omp_file = ws.proj / ".omp" / "extensions" / "instill-sync.ts"
    expect(pi_file.is_file() and not pi_file.is_symlink(), "pi instill-sync.ts is a regular file", failures)
    expect(omp_file.is_file() and not omp_file.is_symlink(), "omp instill-sync.ts is a regular file", failures)
    if pi_file.is_file():
        expect("pi --approve" in pi_file.read_text(), "pi instill-sync.ts carries trust comment", failures)
    if omp_file.is_file():
        expect("pi --approve" not in omp_file.read_text(), "omp instill-sync.ts omits trust comment", failures)
    expect((ws.proj / ".claude" / "settings.json").read_text() == '{"sentinel":"keep"}', "add-hooks leaves .claude/settings.json untouched", failures)
    ledger = json.loads((ws.proj / ".pi" / ".instill-extensions.json").read_text())
    expect(
        {"path": ".pi/extensions/instill-sync.ts", "target": ""} in ledger.get("entries", []),
        "add-hooks records generated entry in ledger",
        failures,
    )
    result = ws.run(binary, "add-hooks", input="")
    expect(result.returncode == 0, f"add-hooks non-TTY rc=0 (got {result.returncode})", failures)


def check_add_hooks_no_target(binary, base, apm_bin, failures):
    ws = make_workspace(base, "add-hooks-no-target", apm_bin)
    seed_skill(ws.lib, "docker", "Docker skill")
    scan_library(ws, binary)
    ws.run(binary, "init", "--targets", "claude")
    session = PtySession([binary, "add-hooks"], ws.proj, ws.env())
    rc, text = session.finish()
    expect(rc == 1, f"add-hooks no-target rc=1 (got {rc}: {text})", failures)
    expect("add-hooks requires a pi or omp target" in text, "add-hooks no-target error names requirement", failures)
    expect(not (ws.proj / ".pi").exists() and not (ws.proj / ".omp").exists(), "add-hooks no-target writes nothing", failures)


def main() -> int:
    binary = sys.argv[1]
    apm_bin = find_apm_bin((1, 0, 2))
    base = pathlib.Path(tempfile.mkdtemp(prefix="instill-ahq15-group4-"))
    failures: list[str] = []
    check_bundle_symlink_suppression(binary, base, apm_bin, failures)
    check_hook_index(binary, base, apm_bin, failures)
    check_bridge_suppresses_warning(binary, base, apm_bin, failures)
    check_omp_extension_routing(binary, base, apm_bin, failures)
    check_prune(binary, base, apm_bin, failures)
    check_add_hooks_pty(binary, base, apm_bin, failures)
    check_add_hooks_no_target(binary, base, apm_bin, failures)
    if failures:
        print(f"{len(failures)} Group 4 check(s) failed")
        return 1
    print("Group 4: all checks passed")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
