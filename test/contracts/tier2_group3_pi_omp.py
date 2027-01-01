#!/usr/bin/env python3
"""Tier 2 Group 3: Pi & OMP targeting + split MCP (instill-ahq.15).

Hermetic E2E against the real apm 1.0.2 binary. Pins the .9 split:
Pi's .pi/mcp.json is 100% APM-owned; OMP's .omp/mcp.json + ledger are
Instill-owned and reconciled from dependencies.mcp only. OMP-only flow
is init --targets omp -> pick --no-sync -> sync (apm install --only=apm,
apm compile --target pi); a skill dep is required for compile to succeed.
"""

import json
import os
import pathlib
import stat
import subprocess
import sys
import tempfile
import time
sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))

from _common import (  # noqa: E402
    expect,
    find_apm_bin,
    make_workspace,
    scan_library,
    seed_instruction,
    seed_mcp_stdio,
    seed_skill,
    write_text,
)


def _seed(ws):
    seed_skill(ws.lib, "docker", "Docker skill")
    seed_instruction(ws.lib, "python-rules", "Python rules")
    seed_mcp_stdio(ws.lib, "local-db", "sqlite-mcp", "Local DB")
    write_text(
        ws.lib / "mcp" / "remote-probe" / "config.json",
        json.dumps(
            {
                "transport": "http",
                "url": "https://example.invalid/mcp",
                "env": ["TOKEN=${TOKEN}"],
                "headers": ["Authorization=Bearer ${TOKEN}"],
                "default_enabled": True,
            }
        ),
    )
    write_text(
        ws.lib / "mcp" / "sse-probe" / "config.json",
        json.dumps(
            {
                "transport": "sse",
                "url": "https://example.invalid/sse",
                "env": ["KEY=${KEY:-fallback}"],
                "headers": ["X-Lit=literal"],
                "default_enabled": False,
            }
        ),
    )


def check_pi_only(binary, base, apm_bin, failures):
    ws = make_workspace(base, "pi-only", apm_bin)
    _seed(ws)
    scan_library(ws, binary)
    result = ws.run(binary, "pick", "--targets", "pi", "skill:docker", "mcp:local-db")
    expect(result.returncode == 0, f"pi-only pick rc=0 (got {result.returncode}: {result.stderr})", failures)
    pi_mcp = ws.proj / ".pi" / "mcp.json"
    expect(pi_mcp.is_file(), "pi-only writes .pi/mcp.json", failures)
    if pi_mcp.is_file():
        doc = json.loads(pi_mcp.read_text())
        server = doc.get("mcpServers", {}).get("local-db", {})
        expect(server.get("command") == "sqlite-mcp", "pi .pi/mcp.json has APM-shaped local-db entry", failures)
        expect("type" not in server, "pi .pi/mcp.json entry is APM-shaped (no type key)", failures)
    expect(not (ws.proj / ".omp").exists(), "pi-only writes no .omp/", failures)
    expect("pi --approve" in result.stdout + result.stderr, "pi-only pick prints workspace-trust warning", failures)
    expect("targets:\n  - pi" in (ws.proj / "apm.yml").read_text(), "pi-only apm.yml targets: [pi]", failures)
    result = ws.run(binary, "status")
    expect(result.returncode == 0, f"pi-only status rc=0 (got {result.returncode}: {result.stderr})", failures)


def check_omp_only(binary, base, apm_bin, failures):
    ws = make_workspace(base, "omp-only", apm_bin)
    _seed(ws)
    scan_library(ws, binary)
    result = ws.run(binary, "init", "--targets", "omp")
    expect(result.returncode == 0, f"init --targets omp rc=0 (got {result.returncode}: {result.stderr})", failures)
    manifest = (ws.proj / "apm.yml").read_text()
    expect("targets:\n  - agent-skills" in manifest, "init --targets omp writes agent-skills backing", failures)
    expect("x-instill:\n  targets:\n    - omp" in manifest, "init --targets omp writes x-instill.targets: [omp]", failures)
    result = ws.run(binary, "pick", "--no-sync", "skill:docker", "mcp:local-db", "instruction:python-rules")
    expect(result.returncode == 0, f"omp-only pick --no-sync rc=0 (got {result.returncode}: {result.stderr})", failures)
    result = ws.run(binary, "sync")
    expect(result.returncode == 0, f"omp-only sync rc=0 (got {result.returncode}: {result.stderr})", failures)
    expect("ok: synced" in result.stdout, "omp-only sync prints ok: synced", failures)
    omp_mcp = ws.proj / ".omp" / "mcp.json"
    expect(omp_mcp.is_file(), "omp-only sync writes .omp/mcp.json", failures)
    if omp_mcp.is_file():
        doc = json.loads(omp_mcp.read_text())
        expect(
            doc.get("$schema") == "https://raw.githubusercontent.com/can1357/oh-my-pi/main/schemas/mcp.schema.json",
            "omp .omp/mcp.json carries OMP $schema",
            failures,
        )
        server = doc.get("mcpServers", {}).get("local-db", {})
        expect(server.get("command") == "sqlite-mcp" and server.get("type") == "stdio", "omp local-db entry has type stdio", failures)
    ledger = ws.proj / ".omp" / ".instill-mcp.json"
    expect(ledger.is_file(), "omp-only sync writes .omp/.instill-mcp.json ledger", failures)
    if ledger.is_file():
        expect(json.loads(ledger.read_text()).get("servers") == ["local-db"], "omp ledger lists local-db", failures)
    expect(not (ws.proj / ".pi").exists(), "omp-only writes no .pi/", failures)
    agents = ws.proj / "AGENTS.md"
    expect(agents.is_file() and "# AGENTS.md" in agents.read_text(), "omp-only sync compiles AGENTS.md via apm compile --target pi", failures)


def check_mixed_targets(binary, base, apm_bin, failures):
    ws = make_workspace(base, "mixed", apm_bin)
    _seed(ws)
    scan_library(ws, binary)
    ws.run(binary, "init", "--targets", "omp,pi")
    result = ws.run(binary, "pick", "--no-sync", "skill:docker", "mcp:local-db")
    expect(result.returncode == 0, f"mixed pick --no-sync rc=0 (got {result.returncode}: {result.stderr})", failures)
    result = ws.run(binary, "sync")
    expect(result.returncode == 0, f"mixed sync rc=0 (got {result.returncode}: {result.stderr})", failures)
    expect((ws.proj / ".pi" / "mcp.json").is_file(), "mixed sync renders APM-owned .pi/mcp.json", failures)
    expect((ws.proj / ".omp" / "mcp.json").is_file(), "mixed sync renders Instill-owned .omp/mcp.json", failures)
    expect((ws.proj / ".omp" / ".instill-mcp.json").is_file(), "mixed sync writes omp ledger", failures)
    expect("pi --approve" in result.stdout + result.stderr, "mixed sync prints pi workspace-trust warning", failures)


def check_omp_env_headers(binary, base, apm_bin, failures):
    ws = make_workspace(base, "omp-env", apm_bin)
    _seed(ws)
    scan_library(ws, binary)
    ws.run(binary, "init", "--targets", "omp")
    result = ws.run(binary, "pick", "--no-sync", "skill:docker", "mcp:remote-probe", "mcp:sse-probe")
    expect(result.returncode == 0, f"omp env pick rc=0 (got {result.returncode}: {result.stderr})", failures)
    result = ws.run(binary, "sync")
    expect(result.returncode == 0, f"omp env sync rc=0 (got {result.returncode}: {result.stderr})", failures)
    doc = json.loads((ws.proj / ".omp" / "mcp.json").read_text())
    servers = doc.get("mcpServers", {})
    http = servers.get("remote-probe", {})
    expect(http.get("type") == "http" and http.get("url") == "https://example.invalid/mcp", "omp http entry preserves type+url", failures)
    expect(http.get("env") == {"TOKEN": "${TOKEN}"}, "omp http entry preserves ${VAR} env", failures)
    expect(http.get("headers") == {"Authorization": "Bearer ${TOKEN}"}, "omp http entry preserves header template", failures)
    sse = servers.get("sse-probe", {})
    expect(sse.get("type") == "sse", "omp sse entry preserves type", failures)
    expect(sse.get("env") == {"KEY": "${KEY:-fallback}"}, "omp sse entry preserves ${VAR:-fallback} env", failures)
    expect(sse.get("headers") == {"X-Lit": "literal"}, "omp sse entry preserves literal header", failures)
    expect("enabled" not in http and sse.get("enabled") is False, "pick propagates default_enabled=false on first write and omits default_enabled=true", failures)
    result = ws.run(binary, "status")
    expect(result.returncode == 0, f"omp env status rc=0 (got {result.returncode})", failures)
    expect("audit waived: config-consistency" in result.stdout, "status waives config-consistency audit for OMP-only", failures)
    expect("waived: OMP-only project" in result.stdout, "status waiver names OMP-only reason", failures)


def check_omp_default_enabled_first_write(binary, base, apm_bin, failures):
    ws = make_workspace(base, "omp-default-enabled", apm_bin)
    _seed(ws)
    scan_library(ws, binary)
    write_text(
        ws.proj / "apm.yml",
        "name: proj\n"
        'version: "0.1.0"\n'
        "targets:\n"
        "  - agent-skills\n"
        "x-instill:\n"
        "  targets:\n"
        "    - omp\n"
        "dependencies:\n"
        "  apm:\n"
        f"    - {ws.lib}/skills/docker\n"
        "  mcp:\n"
        "    - name: local-db\n"
        "      transport: stdio\n"
        "      registry: false\n"
        "      command: sqlite-mcp\n"
        "      default_enabled: false\n"
        "    - name: remote-probe\n"
        "      transport: http\n"
        "      registry: false\n"
        "      url: https://example.invalid/mcp\n"
        "      default_enabled: true\n",
    )
    result = ws.run(binary, "sync")
    expect(result.returncode == 0, f"default_enabled sync rc=0 (got {result.returncode}: {result.stderr})", failures)
    servers = json.loads((ws.proj / ".omp" / "mcp.json").read_text()).get("mcpServers", {})
    expect(servers.get("local-db", {}).get("enabled") is False, "first write sets enabled: false for default_enabled=false", failures)
    expect("enabled" not in servers.get("remote-probe", {}), "default_enabled=true writes no enabled key", failures)



def check_status_audit_version_floor_and_portability(binary, base, apm_bin, failures):
    ws = make_workspace(base, "status-kxn9", apm_bin)
    seed_skill(ws.lib, "docker", "Docker skill")
    scan_library(ws, binary)
    write_text(
        ws.proj / "apm.yml",
        "name: proj\n"
        'version: "0.1.0"\n'
        "targets:\n"
        "  - pi\n"
        "  - agent-skills\n"
        "x-instill:\n"
        "  targets:\n"
        "    - omp\n"
        "    - pi\n"
        "dependencies:\n"
        "  apm:\n"
        f"    - {ws.lib}/skills/docker\n"
        "  mcp:\n"
        "    - name: local-http\n"
        "      transport: http\n"
        "      registry: false\n"
        "      url: http://user:topsecret@127.0.0.1:8080/mcp?token=private\n",
    )
    sync_res = ws.run(binary, "sync")
    expect(sync_res.returncode == 0, f"kxn9 sync rc=0 (got {sync_res.returncode}: {sync_res.stderr})", failures)

    # 1. Production version-floor probing (fake pi/omp below floor on PATH) + portability flags ($LIBRARY-local + loopback HTTP)
    fake_bin = ws.root / "fake-harnesses"
    fake_bin.mkdir(exist_ok=True)
    for name, ver in (("pi", "pi 1.9.0"), ("omp", "omp 19.0.0")):
        script = fake_bin / name
        script.write_text(f"#!/bin/sh\necho \"{ver}\"\n")
        script.chmod(script.stat().st_mode | stat.S_IXUSR)
    env_floor = ws.env()
    env_floor["PATH"] = f"{fake_bin}:{env_floor['PATH']}"
    st_res = subprocess.run([binary, "status"], cwd=ws.proj, env=env_floor, capture_output=True, text=True, timeout=15)
    combined = st_res.stdout + st_res.stderr
    expect(st_res.returncode == 0, f"kxn9 status rc=0 (got {st_res.returncode}: {combined})", failures)
    expect("pi 1.9.0" in combined, f"production status warns on pi below floor (got:\n{combined})", failures)
    expect("omp 19.0.0" in combined, f"production status warns on omp below floor (got:\n{combined})", failures)
    expect("local-only" in combined, f"status flags $LIBRARY-local skill as local-only (got:\n{combined})", failures)
    expect(
        "machine-bound" in combined and "local-http" in combined,
        f"status flags loopback HTTP MCP as machine-bound (got:\n{combined})",
        failures,
    )
    expect(
        "topsecret" not in combined and "token=private" not in combined,
        f"status redacts URL credentials and query values from loopback warnings (got:\n{combined})",
        failures,
    )

    # status --portable must reject the $LIBRARY APM dep AND, when APM is portable, reject the loopback MCP without leaking credentials
    port_res = subprocess.run([binary, "status", "--portable"], cwd=ws.proj, env=env_floor, capture_output=True, text=True, timeout=15)
    expect(port_res.returncode != 0, f"status --portable exits non-zero (got {port_res.returncode})", failures)

    ws_mcp_only = make_workspace(base, "status-kxn9-mcp-portable", apm_bin)
    write_text(
        ws_mcp_only.proj / "apm.yml",
        "name: proj-mcp\n"
        'version: "0.1.0"\n'
        "targets:\n"
        "  - pi\n"
        "dependencies:\n"
        "  mcp:\n"
        "    - name: local-http\n"
        "      transport: http\n"
        "      registry: false\n"
        "      url: http://user:topsecret@127.0.0.1:8080/mcp?token=private\n",
    )
    port_mcp_res = subprocess.run([binary, "status", "--portable"], cwd=ws_mcp_only.proj, env=env_floor, capture_output=True, text=True, timeout=15)
    port_mcp_combined = port_mcp_res.stdout + port_mcp_res.stderr
    expect(port_mcp_res.returncode != 0, f"status --portable rejects loopback MCP when APM is portable (got {port_mcp_res.returncode})", failures)
    expect(
        "local-http" in port_mcp_combined and "127.0.0.1" in port_mcp_combined,
        f"status --portable names server and loopback host (got:\n{port_mcp_combined})",
        failures,
    )
    expect(
        "topsecret" not in port_mcp_combined and "token=private" not in port_mcp_combined,
        f"status --portable redacts URL credentials/query (got:\n{port_mcp_combined})",
        failures,
    )

    # 2. Slow/hanging pi binary on PATH must not hang production status (bounded probe)
    hang_bin = ws.root / "hang-harnesses"
    hang_bin.mkdir(exist_ok=True)
    hang_pi = hang_bin / "pi"
    hang_pi.write_text("#!/bin/sh\nsleep 15\n")
    hang_pi.chmod(hang_pi.stat().st_mode | stat.S_IXUSR)
    env_hang = ws.env()
    env_hang["PATH"] = f"{hang_bin}:{env_hang['PATH']}"
    t0 = time.monotonic()
    hang_res = subprocess.run([binary, "status"], cwd=ws.proj, env=env_hang, capture_output=True, text=True, timeout=15)
    elapsed = time.monotonic() - t0
    expect(hang_res.returncode == 0, f"status with hanging pi exits 0 best-effort (got {hang_res.returncode})", failures)
    expect(elapsed < 6.0, f"status with hanging pi finishes within bounded timeout (elapsed={elapsed:.2f}s)", failures)

    # 3. Malformed apm.lock.yaml AND unsupported lockfile_version cause status to exit non-zero
    write_text(ws.proj / "apm.lock.yaml", "lockfile_version: \"999\"\n")
    unsup_res = subprocess.run([binary, "status"], cwd=ws.proj, env=env_floor, capture_output=True, text=True, timeout=15)
    unsup_combined = unsup_res.stdout + unsup_res.stderr
    expect(unsup_res.returncode != 0, f"status with unsupported lockfile_version exits non-zero (got {unsup_res.returncode}: {unsup_combined})", failures)

    write_text(ws.proj / "apm.lock.yaml", "lockfile_version: [not, valid\n")
    bad_res = subprocess.run([binary, "status"], cwd=ws.proj, env=env_floor, capture_output=True, text=True, timeout=15)
    bad_combined = bad_res.stdout + bad_res.stderr
    expect(bad_res.returncode != 0, f"status with malformed apm.lock.yaml exits non-zero (got {bad_res.returncode}: {bad_combined})", failures)
    expect("LockfileFormatError" in bad_combined, f"status surfaces LockfileFormatError (got:\n{bad_combined})", failures)
def main() -> int:
    binary = sys.argv[1]
    apm_bin = find_apm_bin((1, 0, 2))
    base = pathlib.Path(tempfile.mkdtemp(prefix="instill-ahq15-group3-"))
    failures: list[str] = []
    check_pi_only(binary, base, apm_bin, failures)
    check_omp_only(binary, base, apm_bin, failures)
    check_mixed_targets(binary, base, apm_bin, failures)
    check_omp_env_headers(binary, base, apm_bin, failures)
    check_omp_default_enabled_first_write(binary, base, apm_bin, failures)
    check_status_audit_version_floor_and_portability(binary, base, apm_bin, failures)
    if failures:
        print(f"{len(failures)} Group 3 check(s) failed")
        return 1
    print("Group 3: all checks passed")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
