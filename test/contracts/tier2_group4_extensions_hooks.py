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
import os
import pathlib
import shutil
import stat
import subprocess
import sys
import tempfile
import time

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


def _pid_is_running(pid: int) -> bool:
    res = subprocess.run(["ps", "-o", "stat=", "-p", str(pid)], capture_output=True, text=True)
    if res.returncode != 0:
        return False
    stat_val = res.stdout.strip()
    if not stat_val or stat_val.startswith("Z"):
        return False
    return True


def check_add_hooks_runtime_and_help(binary, base, apm_bin, failures):
    ws = make_workspace(base, "add-hooks-runtime", apm_bin)
    seed_skill(ws.lib, "docker", "Docker skill")
    scan_library(ws, binary)
    ws.run(binary, "init", "--targets", "omp,pi")

    help_res = ws.run(binary, "add-hooks", "--help")
    expect(help_res.returncode == 0, f"add-hooks --help rc=0 (got {help_res.returncode})", failures)
    help_lower = (help_res.stdout + help_res.stderr).lower()
    expect(
        "tty" in help_lower and ("no-op" in help_lower or "noop" in help_lower),
        f"add-hooks --help documents interactive TTY requirement and non-TTY no-op (got: {help_res.stdout!r})",
        failures,
    )

    # Non-TTY on a clean project exits 0 silently with zero files written.
    nontty = ws.run(binary, "add-hooks", input="")
    expect(nontty.returncode == 0, f"add-hooks non-TTY clean rc=0 (got {nontty.returncode})", failures)
    expect(nontty.stdout == "" and nontty.stderr == "", "add-hooks non-TTY clean produces no output", failures)
    expect(not (ws.proj / ".pi").exists() and not (ws.proj / ".omp").exists(), "add-hooks non-TTY clean writes nothing", failures)

    # Generate via PTY and verify both extensions execute under real Node.js (no Bun.spawn).
    session = PtySession([binary, "add-hooks"], ws.proj, ws.env())
    rc, text = session.finish()
    expect(rc == 0, f"add-hooks runtime PTY rc=0 (got {rc}: {text})", failures)

    node_bin = shutil.which("node")
    expect(node_bin is not None, "node binary must be on PATH for instill-sync.ts runtime check", failures)
    if node_bin is None:
        return

    for harness in ("pi", "omp"):
        ext_path = ws.proj / f".{harness}" / "extensions" / "instill-sync.ts"
        if not ext_path.is_file():
            expect(False, f"{harness} instill-sync.ts exists for runtime check", failures)
            continue
        src = ext_path.read_text()
        expect("Bun.spawn" not in src, f"{harness} instill-sync.ts does not use Bun.spawn", failures)
        expect("node:child_process" in src, f"{harness} instill-sync.ts imports node:child_process", failures)

        fake_bin_dir = ws.root / f"fake-bin-{harness}"
        fake_bin_dir.mkdir(exist_ok=True)
        log_file = ws.root / f"spawn-log-{harness}.txt"
        fake_instill = fake_bin_dir / "instill"
        fake_instill.write_text(
            "#!/bin/sh\n"
            'if [ "${FAKE_INSTILL_TRAP_TERM:-0}" = "1" ]; then trap "" TERM; fi\n'
            f'echo "$@" >> "{log_file}"\n'
            'if [ "${FAKE_INSTILL_SLEEP:-0}" != "0" ]; then sleep "$FAKE_INSTILL_SLEEP"; fi\n'
            'exit "${FAKE_INSTILL_EXIT:-0}"\n'
        )
        fake_instill.chmod(fake_instill.stat().st_mode | stat.S_IXUSR)

        # Execute a temporary .mjs copy so any Node version runs the zero-dep ESM without requiring a TS loader.
        ext_mjs = ws.root / f"{harness}-instill-sync.mjs"
        ext_mjs.write_text(src)

        harness_script = """
import { pathToFileURL } from "node:url";
const mod = await import(pathToFileURL(process.argv[1]).href);
const mode = process.argv[2];
let handler;
mod.default({ on(ev, fn) { if (ev === "session_start") handler = fn; } });
if (typeof handler !== "function") {
  console.error("no session_start handler registered");
  process.exit(10);
}
const notes = [];
const ctx = {
  ui: {
    notify(msg, level) {
      if (mode === "throwing-notify") throw new Error("ui crashed");
      notes.push({ msg, level });
    },
  },
};
const ret1 = handler({}, ctx);
if (ret1 !== undefined && typeof ret1?.then === "function") {
  console.error("session_start returned a Promise (blocks startup)");
  process.exit(11);
}
if (mode === "overlap") {
  // Second call while first is still running must not spawn a second instill process.
  handler({}, ctx);
  await new Promise((r) => setTimeout(r, 900));
} else {
  await new Promise((r) => setTimeout(r, 350));
}
console.log(JSON.stringify({ notes }));
"""
        # 1. Overlap & non-blocking check
        env_overlap = os.environ.copy()
        env_overlap["PATH"] = f"{fake_bin_dir}:{os.environ.get('PATH', '')}"
        env_overlap["FAKE_INSTILL_SLEEP"] = "0.5"
        env_overlap["FAKE_INSTILL_EXIT"] = "0"
        r_overlap = subprocess.run(
            [node_bin, "--input-type=module", "-e", harness_script, str(ext_mjs), "overlap"],
            capture_output=True,
            text=True,
            env=env_overlap,
            timeout=10,
        )
        expect(
            r_overlap.returncode == 0,
            f"{harness} node overlap check rc=0 (got {r_overlap.returncode}: stderr={r_overlap.stderr!r})",
            failures,
        )
        if r_overlap.returncode == 0:
            lines = [ln for ln in log_file.read_text().splitlines() if ln.strip()] if log_file.exists() else []
            expect(
                len(lines) == 1 and lines[0] == "sync",
                f"{harness} overlap guard spawns instill sync exactly once (got {lines!r})",
                failures,
            )

        # 2. Non-zero exit notifies softly with warning
        env_fail = os.environ.copy()
        env_fail["PATH"] = f"{fake_bin_dir}:{os.environ.get('PATH', '')}"
        env_fail["FAKE_INSTILL_SLEEP"] = "0"
        env_fail["FAKE_INSTILL_EXIT"] = "7"
        r_fail = subprocess.run(
            [node_bin, "--input-type=module", "-e", harness_script, str(ext_mjs), "nonzero"],
            capture_output=True,
            text=True,
            env=env_fail,
            timeout=10,
        )
        expect(
            r_fail.returncode == 0,
            f"{harness} node nonzero check rc=0 (got {r_fail.returncode}: stderr={r_fail.stderr!r})",
            failures,
        )
        if r_fail.returncode == 0:
            payload = json.loads(r_fail.stdout.strip().splitlines()[-1])
            notes = payload.get("notes", [])
            expect(
                len(notes) == 1 and notes[0].get("level") == "warning" and "7" in notes[0].get("msg", ""),
                f"{harness} nonzero exit emits warning notification with exit code (got {notes!r})",
                failures,
            )

        # 3. Missing instill binary (ENOENT) notifies softly without throwing
        env_enoent = os.environ.copy()
        env_enoent["PATH"] = str(ws.root / "empty-path")
        (ws.root / "empty-path").mkdir(exist_ok=True)
        r_enoent = subprocess.run(
            [node_bin, "--input-type=module", "-e", harness_script, str(ext_mjs), "enoent"],
            capture_output=True,
            text=True,
            env=env_enoent,
            timeout=10,
        )
        expect(
            r_enoent.returncode == 0,
            f"{harness} node ENOENT check rc=0 (got {r_enoent.returncode}: stderr={r_enoent.stderr!r})",
            failures,
        )
        if r_enoent.returncode == 0:
            payload = json.loads(r_enoent.stdout.strip().splitlines()[-1])
            notes = payload.get("notes", [])
            expect(
                len(notes) == 1 and notes[0].get("level") == "warning",
                f"{harness} ENOENT emits warning notification (got {notes!r})",
                failures,
            )

        # 4. Throwing ctx.ui.notify AND throwing ctx.ui getter (stale Pi context after reload) are swallowed cleanly
        r_throw = subprocess.run(
            [node_bin, "--input-type=module", "-e", harness_script, str(ext_mjs), "throwing-notify"],
            capture_output=True,
            text=True,
            env=env_enoent,
            timeout=10,
        )
        expect(
            r_throw.returncode == 0,
            f"{harness} throwing ctx.ui.notify is swallowed cleanly (got {r_throw.returncode}: stderr={r_throw.stderr!r})",
            failures,
        )
        stale_getter_script = """
import { pathToFileURL } from "node:url";
const mod = await import(pathToFileURL(process.argv[1]).href);
let handler;
mod.default({ on(ev, fn) { if (ev === "session_start") handler = fn; } });
const ctx = {};
Object.defineProperty(ctx, "ui", {
  get() { throw new Error("stale session context"); },
});
handler({}, ctx);
await new Promise((r) => setTimeout(r, 300));
"""
        r_stale = subprocess.run(
            [node_bin, "--input-type=module", "-e", stale_getter_script, str(ext_mjs)],
            capture_output=True,
            text=True,
            env=env_fail,
            timeout=10,
        )
        expect(
            r_stale.returncode == 0,
            f"{harness} throwing ctx.ui getter is swallowed cleanly (got {r_stale.returncode}: stderr={r_stale.stderr!r})",
            failures,
        )

        # 4b. Reloading the extension module (cache-busted re-import, simulating Pi ctx.reload()) preserves overlap guard
        reload_script = """
import { pathToFileURL } from "node:url";
const baseUrl = pathToFileURL(process.argv[1]).href;
const mod1 = await import(baseUrl + "?reload=1");
const mod2 = await import(baseUrl + "?reload=2");
let h1, h2;
mod1.default({ on(ev, fn) { if (ev === "session_start") h1 = fn; } });
mod2.default({ on(ev, fn) { if (ev === "session_start") h2 = fn; } });
const ctx = { ui: { notify() {} } };
h1({}, ctx);
h2({}, ctx);
await new Promise((r) => setTimeout(r, 700));
"""
        if log_file.exists():
            log_file.unlink()
        r_reload = subprocess.run(
            [node_bin, "--input-type=module", "-e", reload_script, str(ext_mjs)],
            capture_output=True,
            text=True,
            env=env_overlap,
            timeout=10,
        )
        expect(
            r_reload.returncode == 0,
            f"{harness} reload overlap check rc=0 (got {r_reload.returncode}: stderr={r_reload.stderr!r})",
            failures,
        )
        if r_reload.returncode == 0:
            reload_lines = [ln for ln in log_file.read_text().splitlines() if ln.strip()] if log_file.exists() else []
            expect(
                len(reload_lines) == 1,
                f"{harness} reload overlap guard spawns instill sync exactly once across module reload (got {reload_lines!r})",
                failures,
            )

        # 5. Timeout terminates a SIGTERM-ignoring child AND its delegated grandchild, emits warning, and resets guard
        fast_mjs = ws.root / f"{harness}-instill-sync-fast.mjs"
        fast_mjs.write_text(src.replace("120000", "150", 1))
        to_gpid_file = ws.root / f"timeout-gpids-{harness}.txt"
        to_fake_dir = ws.root / f"fake-bin-timeout-{harness}"
        to_fake_dir.mkdir(exist_ok=True)
        to_fake = to_fake_dir / "instill"
        to_fake.write_text(
            "#!/bin/sh\n"
            'trap "" TERM\n'
            f'echo "$@" >> "{log_file}"\n'
            "sleep 5 &\n"
            f'echo "$!" >> "{to_gpid_file}"\n'
            "wait\n"
        )
        to_fake.chmod(to_fake.stat().st_mode | stat.S_IXUSR)
        timeout_script = """
import { pathToFileURL } from "node:url";
const mod = await import(pathToFileURL(process.argv[1]).href);
let handler;
mod.default({ on(ev, fn) { if (ev === "session_start") handler = fn; } });
const notes = [];
const ctx = { ui: { notify(msg, level) { notes.push({ msg, level }); } } };
handler({}, ctx);
await new Promise((r) => setTimeout(r, 450));
// Second session_start after timeout must run a new sync (proving guard reset).
handler({}, ctx);
await new Promise((r) => setTimeout(r, 450));
console.log(JSON.stringify({ notes }));
"""
        env_to = os.environ.copy()
        env_to["PATH"] = f"{to_fake_dir}:{os.environ.get('PATH', '')}"
        to_runtimes = [("node", [node_bin, "--input-type=module", "-e"])]
        bun_bin_to = shutil.which("bun")
        if bun_bin_to is not None:
            to_runtimes.append(("bun", [bun_bin_to, "-e"]))
        for to_rt_name, to_rt_cmd in to_runtimes:
            if log_file.exists():
                log_file.unlink()
            if to_gpid_file.exists():
                to_gpid_file.unlink()
            r_to = subprocess.run(
                [*to_rt_cmd, timeout_script, str(fast_mjs)],
                capture_output=True,
                text=True,
                env=env_to,
                timeout=10,
            )
            expect(
                r_to.returncode == 0,
                f"{harness} ({to_rt_name}) SIGTERM-trapping timeout check rc=0 (got {r_to.returncode}: stderr={r_to.stderr!r})",
                failures,
            )
            if r_to.returncode == 0:
                payload = json.loads(r_to.stdout.strip().splitlines()[-1])
                notes = payload.get("notes", [])
                spawned = [ln for ln in log_file.read_text().splitlines() if ln.strip()] if log_file.exists() else []
                gpids = [int(ln.strip()) for ln in to_gpid_file.read_text().splitlines() if ln.strip()] if to_gpid_file.exists() else []
                expect(
                    len(notes) == 2 and all(n.get("level") == "warning" and "timed out" in n.get("msg", "").lower() for n in notes),
                    f"{harness} ({to_rt_name}) timeout terminates SIGTERM-ignoring child and allows follow-up sync (got notes={notes!r})",
                    failures,
                )
                expect(
                    len(spawned) == 2,
                    f"{harness} ({to_rt_name}) follow-up session_start after timeout spawns a second sync (got {spawned!r})",
                    failures,
                )
                expect(
                    len(gpids) == 2,
                    f"{harness} ({to_rt_name}) timeout fixture recorded 2 delegated grandchildren (got {gpids!r})",
                    failures,
                )
                for gpid in gpids:
                    alive = True
                    for _ in range(10):
                        if not _pid_is_running(gpid):
                            alive = False
                            break
                        time.sleep(0.05)
                    if alive:
                        try:
                            os.kill(gpid, 9)
                        except ProcessLookupError:
                            pass
                    expect(
                        not alive,
                        f"{harness} ({to_rt_name}) timeout terminates delegated grandchild (pid {gpid} still alive)",
                        failures,
                    )
        # 6. Harness exit, host exit-override, SIGTERM, and SIGINT terminate the entire sync process tree promptly
        for stop_mode in ("exit", "exit_host_override", "exit_same_turn_prepend", "sigterm", "sigint"):
            pid_file = ws.root / f"{stop_mode}-child-pid-{harness}.txt"
            gpid_file = ws.root / f"{stop_mode}-grandchild-pid-{harness}.txt"
            exit_fake_dir = ws.root / f"fake-bin-{stop_mode}-{harness}"
            exit_fake_dir.mkdir(exist_ok=True)
            exit_fake = exit_fake_dir / "instill"
            exit_fake.write_text(
                "#!/bin/sh\n"
                'trap "" TERM\n'
                f'echo "$$" > "{pid_file}"\n'
                "sleep 5 &\n"
                f'echo "$!" > "{gpid_file}"\n'
                "wait\n"
            )
            exit_fake.chmod(exit_fake.stat().st_mode | stat.S_IXUSR)
            wait_marker = f'const deadline = Date.now() + 2000; while (!existsSync("{gpid_file}") && Date.now() < deadline) {{ await new Promise((r) => setTimeout(r, 20)); }}'
            if stop_mode == "exit":
                driver = f"""
import {{ pathToFileURL }} from "node:url";
import {{ existsSync }} from "node:fs";
const mod = await import(pathToFileURL(process.argv[1]).href);
let handler;
mod.default({{ on(ev, fn) {{ if (ev === "session_start") handler = fn; }} }});
handler({{}}, {{ ui: {{ notify() {{}} }} }});
{wait_marker}
"""
            elif stop_mode == "exit_host_override":
                driver = f"""
import {{ pathToFileURL }} from "node:url";
import {{ existsSync }} from "node:fs";
process.on("exit", () => process.exit(42));
const mod = await import(pathToFileURL(process.argv[1]).href);
let handler;
mod.default({{ on(ev, fn) {{ if (ev === "session_start") handler = fn; }} }});
handler({{}}, {{ ui: {{ notify() {{}} }} }});
{wait_marker}
"""
            elif stop_mode == "exit_same_turn_prepend":
                driver = f"""
import {{ pathToFileURL }} from "node:url";
import {{ existsSync }} from "node:fs";
const mod = await import(pathToFileURL(process.argv[1]).href);
let handler;
mod.default({{ on(ev, fn) {{ if (ev === "session_start") handler = fn; }} }});
handler({{}}, {{ ui: {{ notify() {{}} }} }});
{wait_marker}
process.prependListener("exit", () => process.exit(42));
process.exit(0);
"""
            else:
                sig_name = "SIGTERM" if stop_mode == "sigterm" else "SIGINT"
                driver = f"""
import {{ pathToFileURL }} from "node:url";
import {{ existsSync }} from "node:fs";
const mod = await import(pathToFileURL(process.argv[1]).href);
let handler;
mod.default({{ on(ev, fn) {{ if (ev === "session_start") handler = fn; }} }});
handler({{}}, {{ ui: {{ notify() {{}} }} }});
{wait_marker}
process.kill(process.pid, "{sig_name}");
await new Promise((r) => setTimeout(r, 5000));
"""
            env_stop = os.environ.copy()
            env_stop["PATH"] = f"{exit_fake_dir}:{os.environ.get('PATH', '')}"
            t0 = time.monotonic()
            r_stop = subprocess.run(
                [node_bin, "--input-type=module", "-e", driver, str(ext_mjs)],
                capture_output=True,
                text=True,
                env=env_stop,
                timeout=10,
            )
            elapsed = time.monotonic() - t0
            if stop_mode == "exit":
                expect(
                    r_stop.returncode == 0,
                    f"{harness} exit-cleanup check rc=0 (got {r_stop.returncode}: stderr={r_stop.stderr!r})",
                    failures,
                )
            elif stop_mode in ("exit_host_override", "exit_same_turn_prepend"):
                expect(
                    r_stop.returncode == 42,
                    f"{harness} {stop_mode} preserves rc=42 (got {r_stop.returncode}: stderr={r_stop.stderr!r})",
                    failures,
                )
            elif stop_mode == "sigterm":
                expect(
                    r_stop.returncode in (-15, 143),
                    f"{harness} SIGTERM preserves signal-exit status -15/143 (got {r_stop.returncode}: stderr={r_stop.stderr!r})",
                    failures,
                )
            else:
                expect(
                    r_stop.returncode in (-2, 130),
                    f"{harness} SIGINT preserves signal-exit status -2/130 (got {r_stop.returncode}: stderr={r_stop.stderr!r})",
                    failures,
                )
            expect(
                elapsed < 2.0,
                f"{harness} {stop_mode} finishes promptly without waiting on 5s child (elapsed={elapsed:.2f}s)",
                failures,
            )
            expect(pid_file.exists(), f"{harness} {stop_mode} spawned fake instill child (PID marker missing)", failures)
            expect(gpid_file.exists(), f"{harness} {stop_mode} spawned delegated grandchild (PID marker missing)", failures)
            for label, marker in (("child", pid_file), ("grandchild", gpid_file)):
                if not marker.exists():
                    continue
                target_pid = int(marker.read_text().strip())
                alive = True
                for _ in range(10):
                    if not _pid_is_running(target_pid):
                        alive = False
                        break
                    time.sleep(0.05)
                if alive:
                    try:
                        os.kill(target_pid, 9)
                    except ProcessLookupError:
                        pass
                expect(
                    not alive,
                    f"{harness} {stop_mode} terminates {label} (pid {target_pid} still alive)",
                    failures,
                )

        # 7. One-shot host SIGTERM/SIGINT listeners (pre-registered, post-prepended, and removed) on Node and Bun
        signal_runtimes = [("node", [node_bin, "--input-type=module", "-e"])]
        bun_bin = shutil.which("bun")
        if bun_bin is not None:
            signal_runtimes.append(("bun", [bun_bin, "-e"]))
        for rt_name, rt_cmd in signal_runtimes:
            for sig_name in ("SIGTERM", "SIGINT"):
                for reg_order in ("pre", "post_prepend", "removed"):
                    sig_pid_file = ws.root / f"sig-{rt_name}-{sig_name}-{reg_order}-cpid-{harness}.txt"
                    sig_gpid_file = ws.root / f"sig-{rt_name}-{sig_name}-{reg_order}-gpid-{harness}.txt"
                    sig_fake_dir = ws.root / f"fake-bin-sig-{rt_name}-{sig_name}-{reg_order}-{harness}"
                    sig_fake_dir.mkdir(exist_ok=True)
                    sig_fake = sig_fake_dir / "instill"
                    sig_fake.write_text(
                        "#!/bin/sh\n"
                        'trap "" TERM\n'
                        f'echo "$$" > "{sig_pid_file}"\n'
                        "sleep 5 &\n"
                        f'echo "$!" > "{sig_gpid_file}"\n'
                        "wait\n"
                    )
                    sig_fake.chmod(sig_fake.stat().st_mode | stat.S_IXUSR)
                    if reg_order == "pre":
                        host_sig_script = f"""
import {{ pathToFileURL }} from "node:url";
process.once("{sig_name}", () => {{
  setTimeout(() => process.exit(42), 100);
}});
const mod = await import(pathToFileURL(process.argv[1]).href);
let handler;
mod.default({{ on(ev, fn) {{ if (ev === "session_start") handler = fn; }} }});
handler({{}}, {{ ui: {{ notify() {{}} }} }});
setTimeout(() => process.kill(process.pid, "{sig_name}"), 120);
await new Promise((r) => setTimeout(r, 2000));
"""
                    elif reg_order == "post_prepend":
                        host_sig_script = f"""
import {{ pathToFileURL }} from "node:url";
const mod = await import(pathToFileURL(process.argv[1]).href);
let handler;
mod.default({{ on(ev, fn) {{ if (ev === "session_start") handler = fn; }} }});
handler({{}}, {{ ui: {{ notify() {{}} }} }});
process.prependOnceListener("{sig_name}", () => {{
  setTimeout(() => process.exit(42), 100);
}});
setTimeout(() => process.kill(process.pid, "{sig_name}"), 120);
await new Promise((r) => setTimeout(r, 2000));
"""
                    else:
                        host_sig_script = f"""
import {{ pathToFileURL }} from "node:url";
const hostFn = () => process.exit(42);
process.once("{sig_name}", hostFn);
const mod = await import(pathToFileURL(process.argv[1]).href);
let handler;
mod.default({{ on(ev, fn) {{ if (ev === "session_start") handler = fn; }} }});
handler({{}}, {{ ui: {{ notify() {{}} }} }});
process.removeListener("{sig_name}", hostFn);
setTimeout(() => process.kill(process.pid, "{sig_name}"), 120);
await new Promise((r) => setTimeout(r, 2000));
"""
                    env_sig = os.environ.copy()
                    env_sig["PATH"] = f"{sig_fake_dir}:{os.environ.get('PATH', '')}"
                    r_host_sig = subprocess.run(
                        [*rt_cmd, host_sig_script, str(ext_mjs)],
                        capture_output=True,
                        text=True,
                        env=env_sig,
                        timeout=10,
                    )
                    if reg_order == "removed":
                        want_codes = (-15, 143) if sig_name == "SIGTERM" else (-2, 130)
                        expect(
                            r_host_sig.returncode in want_codes,
                            f"{harness} ({rt_name}) removed host {sig_name} listener restores default signal exit {want_codes} (got {r_host_sig.returncode}: stderr={r_host_sig.stderr!r})",
                            failures,
                        )
                    else:
                        expect(
                            r_host_sig.returncode == 42,
                            f"{harness} ({rt_name}) preserves {reg_order} one-shot host {sig_name} async shutdown rc=42 (got {r_host_sig.returncode}: stderr={r_host_sig.stderr!r})",
                            failures,
                        )
                    expect(sig_pid_file.exists(), f"{harness} ({rt_name}) {reg_order} {sig_name} spawned child", failures)
                    expect(sig_gpid_file.exists(), f"{harness} ({rt_name}) {reg_order} {sig_name} spawned grandchild", failures)
                    for label, marker in (("child", sig_pid_file), ("grandchild", sig_gpid_file)):
                        if not marker.exists():
                            continue
                        target_pid = int(marker.read_text().strip())
                        alive = True
                        for _ in range(10):
                            if not _pid_is_running(target_pid):
                                alive = False
                                break
                            time.sleep(0.05)
                        if alive:
                            try:
                                os.kill(target_pid, 9)
                            except ProcessLookupError:
                                pass
                        expect(
                            not alive,
                            f"{harness} ({rt_name}) {reg_order} {sig_name} terminates {label} (pid {target_pid} still alive)",
                            failures,
                        )
        # 8. Leader death while delegated grandchild is alive cleans up grandchild on close BEFORE host exits
        leader_gpid_file = ws.root / f"leader-death-gpid-{harness}.txt"
        leader_fake_dir = ws.root / f"fake-bin-leader-{harness}"
        leader_fake_dir.mkdir(exist_ok=True)
        leader_fake = leader_fake_dir / "instill"
        leader_fake.write_text(
            "#!/bin/sh\n"
            "sleep 5 &\n"
            f'echo "$!" > "{leader_gpid_file}"\n'
            "exit 1\n"
        )
        leader_fake.chmod(leader_fake.stat().st_mode | stat.S_IXUSR)
        leader_driver = f"""
import {{ pathToFileURL }} from "node:url";
import {{ readFileSync, existsSync }} from "node:fs";
import {{ spawnSync }} from "node:child_process";
const mod = await import(pathToFileURL(process.argv[1]).href);
let handler;
mod.default({{ on(ev, fn) {{ if (ev === "session_start") handler = fn; }} }});
const notes = [];
handler({{}}, {{ ui: {{ notify(msg, level) {{ notes.push({{ msg, level }}); }} }} }});
await new Promise((r) => setTimeout(r, 350));
// Inspect while the host process is STILL ALIVE so the exit hook cannot mask missing close cleanup.
const hasGpid = existsSync("{leader_gpid_file}");
let gpidAlive = true;
if (hasGpid) {{
  const gpid = readFileSync("{leader_gpid_file}", "utf8").trim();
  for (let i = 0; i < 10; i++) {{
    const ps = spawnSync("ps", ["-o", "stat=", "-p", gpid], {{ encoding: "utf8" }});
    const st = (ps.stdout || "").trim();
    if (ps.status !== 0 || !st || st.startsWith("Z")) {{
      gpidAlive = false;
      break;
    }}
    await new Promise((r) => setTimeout(r, 50));
  }}
}}
console.log(JSON.stringify({{ notes, hasGpid, gpidAlive }}));
"""
        env_leader = os.environ.copy()
        env_leader["PATH"] = f"{leader_fake_dir}:{os.environ.get('PATH', '')}"
        r_leader = subprocess.run(
            [node_bin, "--input-type=module", "-e", leader_driver, str(ext_mjs)],
            capture_output=True,
            text=True,
            env=env_leader,
            timeout=10,
        )
        expect(
            r_leader.returncode == 0,
            f"{harness} leader-death check rc=0 (got {r_leader.returncode}: stderr={r_leader.stderr!r})",
            failures,
        )
        if r_leader.returncode == 0:
            payload = json.loads(r_leader.stdout.strip().splitlines()[-1])
            expect(payload.get("hasGpid") is True, f"{harness} leader-death spawned grandchild", failures)
            expect(
                len(payload.get("notes", [])) == 1,
                f"{harness} leader-death settled and emitted warning while host alive (got {payload.get('notes')!r})",
                failures,
            )
            expect(
                payload.get("gpidAlive") is False,
                f"{harness} leader exit cleaned up grandchild on close BEFORE host exited",
                failures,
            )
        if leader_gpid_file.exists():
            lgpid = int(leader_gpid_file.read_text().strip())
            if _pid_is_running(lgpid):
                try:
                    os.kill(lgpid, 9)
                except ProcessLookupError:
                    pass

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
    check_add_hooks_runtime_and_help(binary, base, apm_bin, failures)
    if failures:
        print(f"{len(failures)} Group 4 check(s) failed")
        return 1
    print("Group 4: all checks passed")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
