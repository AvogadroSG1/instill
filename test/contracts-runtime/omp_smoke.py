#!/usr/bin/env python3
"""Tier 3 OMP runtime smoke (instill-ahq.16): real `omp render-system`.

Equips an isolated-HOME project with a skill, an instruction compiled to
AGENTS.md, a stdio MCP server, and a symlinked OKF-shaped extension routed
via `omp/extensions/**` (the only routing omp loads), then verifies
`omp render-system` discovers all four with empty stderr and no LLM call.
"""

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
        omp_bin = find_harness_bin("omp", (19, 8, 6), "OMP_BIN")
    except HarnessError as error:
        print(str(error), file=sys.stderr)
        return 2
    apm_bin = find_apm_bin((1, 0, 2))
    base = pathlib.Path(tempfile.mkdtemp(prefix="instill-ahq16-omp-"))
    failures: list[str] = []
    try:
        ws = make_workspace(base, "omp", apm_bin)
        equip_project(ws, binary, "omp", "omp/extensions/okf-omp.ts", failures)
        expect((ws.proj / ".omp" / "extensions" / "okf-omp.ts").is_symlink(),
               "omp extension is a symlink under .omp/extensions", failures)
        expect((ws.proj / ".omp" / "mcp.json").is_file(), ".omp/mcp.json exists", failures)
        expect((ws.proj / "AGENTS.md").is_file(), "AGENTS.md exists", failures)

        result = subprocess.run(
            [omp_bin, "render-system"],
            cwd=ws.proj,
            env=scrub_env(ws.env()),
            capture_output=True,
            text=True,
            timeout=120,
        )
        expect(result.returncode == 0, f"omp render-system exits 0 (got {result.returncode})", failures)
        expect(result.stderr == "", f"omp render-system writes nothing to stderr: {result.stderr!r}", failures)
        expect("- docker: Docker skill" in result.stdout, "render-system lists the docker skill", failures)
        expect('# python-rules' in result.stdout, "render-system embeds AGENTS.md instruction", failures)
        expect("mcp__local_db_fake_db_query" in result.stdout,
               "render-system discovers the MCP server tool", failures)
        expect("`okf_probe` — OKF probe tool" in result.stdout,
               "render-system discovers the symlinked extension tool", failures)
    finally:
        shutil.rmtree(base, ignore_errors=True)
    if failures:
        print(f"{len(failures)} OMP smoke check(s) failed")
        return 1
    print("OMP smoke: all checks passed")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
