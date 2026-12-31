#!/usr/bin/env python3
"""Executable E2E contract for instill-ahq.14 Tier 2 Group 2.

Source pinning against real APM >= 1.0.2 with 100% offline local bare Git
fixtures served by `git daemon`: skill-repo add/update (atomic, PTY
diff-review gated), plugin-marketplace add (ephemeral snapshot, no disk
mirror), and immutable `sync --frozen` drift detection.

RED contract: the harness and assertions are the deliverable; the binary
behavior they pin is already implemented by pieces .8/.12/.13. The contract
goes green once the CI wiring (APM 1.0.2 pin + `mise run contracts`) lands.
"""

import json
import pathlib
import shutil
import subprocess
import sys
import tempfile

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
from _common import (  # noqa: E402
    GitDaemon,
    PtySession,
    commit_all,
    expect,
    find_apm_bin,
    git_run,
    init_bare,
    init_work,
    make_workspace,
    push_origin,
    read_csv_rows,
    scan_library,
    seed_skill,
    snapshot_tree,
    write_text,
)


def build_skill_repo(base: pathlib.Path, daemon: GitDaemon) -> tuple[pathlib.Path, str]:
    """v1 ai_support-shaped repo: nested skills under skills/<category>/<name>."""
    bare = base / "repos" / "ai_support.git"
    init_bare(bare)
    work = base / "work" / "ai_support"
    init_work(work)
    git_run(work, "remote", "add", "origin", str(bare))
    write_text(
        work / "skills" / "cloud" / "eks" / "SKILL.md",
        "---\nname: eks\ndescription: EKS skill\n---\n# eks v1\n",
    )
    write_text(
        work / "skills" / "devops" / "docker" / "SKILL.md",
        "---\nname: docker\ndescription: Docker skill v1\n---\n# docker v1\n",
    )
    sha = commit_all(work, "v1: initial skills")
    push_origin(work)
    return work, sha


def bump_skill_repo(work: pathlib.Path) -> str:
    """v2: change docker, add kubectl; description of docker must be preserved."""
    write_text(
        work / "skills" / "devops" / "docker" / "SKILL.md",
        "---\nname: docker\ndescription: Docker skill v2\n---\n# docker v2\n",
    )
    write_text(
        work / "skills" / "devops" / "kubectl" / "SKILL.md",
        "---\nname: kubectl\ndescription: kubectl skill\n---\n# kubectl v1\n",
    )
    return commit_all(work, "v2: docker + kubectl")


def check_skill_repo_add(binary: str, base: pathlib.Path, apm_bin: str, failures: list[str]) -> None:
    ws = make_workspace(base, "skill-repo-add", apm_bin)
    with GitDaemon(base / "repos") as daemon:
        work, sha = build_skill_repo(base, daemon)
        result = ws.run(binary, "library", "add", "skill-repo", daemon.url("ai_support"))
        expect(result.returncode == 0, f"skill-repo add succeeds: {result.stdout}{result.stderr}", failures)
        rows = read_csv_rows(ws.lib / "skills" / "catalog.csv")
        by_name = {row["name"]: row for row in rows}
        expect("ai_support/cloud/eks" in by_name, "skill-repo add catalogs nested skill by <repo>/<rel>", failures)
        expect("ai_support/devops/docker" in by_name, "skill-repo add catalogs second nested skill", failures)
        if "ai_support/devops/docker" in by_name:
            row = by_name["ai_support/devops/docker"]
            expect(row["category"] == "devops", "skill-repo add uses folder category", failures)
            expect(row["path"] == "skills/devops/docker", "skill-repo add records repo-relative path", failures)
            expect(row["ref"] == sha, "skill-repo add pins the HEAD sha", failures)
            expect(row["description"] == "Docker skill v1", "skill-repo add takes frontmatter description", failures)
        sidecar = json.loads((ws.lib / "skills" / "skill-repos.json").read_text())
        repos = sidecar.get("repositories", {})
        expect(len(repos) == 1, "skill-repo add writes one sidecar repository", failures)
        entry = next(iter(repos.values()), [{}])[0]
        expect(entry.get("prefix") == "ai_support", "sidecar records the namespace prefix", failures)
        expect(entry.get("sha") == sha, "sidecar records the pinned sha", failures)


def check_skill_repo_update(binary: str, base: pathlib.Path, apm_bin: str, failures: list[str]) -> None:
    ws = make_workspace(base, "skill-repo-update", apm_bin)
    fixture = base / "skill-repo-update"
    with GitDaemon(fixture / "repos") as daemon:
        work, sha_v1 = build_skill_repo(fixture, daemon)
        add = ws.run(binary, "library", "add", "skill-repo", daemon.url("ai_support"))
        expect(add.returncode == 0, f"skill-repo update fixture add succeeds: {add.stdout}{add.stderr}", failures)
        sha_v2 = bump_skill_repo(work)
        push_origin(work)

        dry = ws.run(binary, "library", "update", "skill-repo", "ai_support", "--dry-run")
        expect(dry.returncode != 0, f"non-TTY --dry-run requires confirmation (got {dry.returncode})", failures)
        expect(
            "pass --yes" in (dry.stdout + dry.stderr),
            "non-TTY update names --yes",
            failures,
        )

        updated = ws.run(binary, "library", "update", "skill-repo", "ai_support", "--yes")
        expect(updated.returncode == 0, f"skill-repo update --yes succeeds: {updated.stdout}{updated.stderr}", failures)
        rows = read_csv_rows(ws.lib / "skills" / "catalog.csv")
        by_name = {row["name"]: row for row in rows}
        expect("ai_support/devops/kubectl" in by_name, "update adds the new skill atomically", failures)
        if "ai_support/devops/docker" in by_name:
            expect(by_name["ai_support/devops/docker"]["ref"] == sha_v2, "update advances the pinned sha", failures)
            expect(
                by_name["ai_support/devops/docker"]["description"] == "Docker skill v1",
                "update preserves the existing catalog description",
                failures,
            )
        sidecar = json.loads((ws.lib / "skills" / "skill-repos.json").read_text())
        entry = next(iter(sidecar.get("repositories", {}).values()), [{}])[0]
        # The sidecar records discovery-time scan rules (prefix/root), not a
        # live pin: the catalog refs above are the pin that advances.
        expect(entry.get("prefix") == "ai_support", "update keeps the sidecar discovery record", failures)

        again = ws.run(binary, "library", "update", "skill-repo", "ai_support", "--yes")
        expect(again.returncode == 0, f"second update is a silent no-op (got {again.returncode})", failures)


def check_skill_repo_update_pty_decline(binary: str, base: pathlib.Path, apm_bin: str, failures: list[str]) -> None:
    ws = make_workspace(base, "skill-repo-pty", apm_bin)
    fixture = base / "skill-repo-pty"
    with GitDaemon(fixture / "repos") as daemon:
        work, _sha_v1 = build_skill_repo(fixture, daemon)
        add = ws.run(binary, "library", "add", "skill-repo", daemon.url("ai_support"))
        expect(add.returncode == 0, f"PTY fixture add succeeds: {add.stdout}{add.stderr}", failures)
        bump_skill_repo(work)
        push_origin(work)
        before = snapshot_tree(ws.lib)

        session = PtySession(
            [binary, "library", "update", "skill-repo", "ai_support"],
            ws.proj,
            ws.env(),
            timeout=60,
        )
        expect(session.wait_for("Update Library pin? [y/N]"), "diff-review shows the confirmation prompt", failures)
        text = session.text()
        expect("update skill-repo ai_support:" in text, "diff-review names the repository and pin change", failures)
        expect("commit(s) between" in text, "diff-review lists commits between pins", failures)
        expect("changed files" in text, "diff-review lists changed files", failures)
        expect("skills/devops/docker/SKILL.md" in text, "diff-review names the changed skill file", failures)
        session.send(b"n\r")
        rc, _ = session.finish()
        expect(rc == 0, f"declining the diff-review exits 0 (got {rc})", failures)
        expect(snapshot_tree(ws.lib) == before, "declining the diff-review leaves the library untouched", failures)


def build_marketplace(base: pathlib.Path, daemon: GitDaemon) -> tuple[pathlib.Path, str]:
    bare = base / "repos" / "mkt.git"
    init_bare(bare)
    work = base / "work" / "mkt"
    init_work(work)
    git_run(work, "remote", "add", "origin", str(bare))
    write_text(
        work / ".claude-plugin" / "marketplace.json",
        json.dumps(
            {
                "name": "acme",
                "plugins": [
                    {"name": "docker", "description": "Docker plugin", "source": "plugins/docker"},
                    {"name": "kubectl", "description": "kubectl plugin", "source": "plugins/kubectl"},
                ],
            }
        ),
    )
    write_text(
        work / "plugins" / "docker" / ".claude-plugin" / "plugin.json",
        json.dumps({"name": "docker", "version": "1.0.0", "description": "Docker plugin"}),
    )
    write_text(
        work / "plugins" / "kubectl" / ".claude-plugin" / "plugin.json",
        json.dumps({"name": "kubectl", "version": "1.0.0", "description": "kubectl plugin"}),
    )
    sha = commit_all(work, "v1: acme marketplace")
    push_origin(work)
    return work, sha


def check_plugin_marketplace(binary: str, base: pathlib.Path, apm_bin: str, failures: list[str]) -> None:
    ws = make_workspace(base, "marketplace", apm_bin)
    fixture = base / "marketplace"
    with GitDaemon(fixture / "repos") as daemon:
        _work, sha = build_marketplace(fixture, daemon)
        result = ws.run(binary, "library", "add", "plugin-marketplace", daemon.url("mkt"))
        expect(result.returncode == 0, f"plugin-marketplace add succeeds: {result.stdout}{result.stderr}", failures)
        expect(
            "added plugin marketplace acme" in result.stdout and ": 2 plugins" in result.stdout,
            "marketplace add reports the marketplace and plugin count",
            failures,
        )
        rows = read_csv_rows(ws.lib / "plugins" / "catalog.csv")
        by_name = {row["name"]: row for row in rows}
        expect("acme/docker" in by_name, "marketplace add catalogs <marketplace>/<plugin>", failures)
        expect("acme/kubectl" in by_name, "marketplace add catalogs the second plugin", failures)
        if "acme/docker" in by_name:
            row = by_name["acme/docker"]
            expect(row["path"] == "plugins/docker", "marketplace row records the repo-relative source", failures)
            expect(row["ref"] == sha, "marketplace row pins the marketplace sha", failures)
            expect(row.get("marketplace_format") == "claude", "marketplace row records the claude format", failures)
        expect(
            not (ws.lib / "plugins" / "marketplaces").exists(),
            "marketplace add creates no $LIBRARY/plugins/marketplaces disk mirror",
            failures,
        )


def check_sync_frozen(binary: str, base: pathlib.Path, apm_bin: str, failures: list[str]) -> None:
    ws = make_workspace(base, "sync-frozen", apm_bin)
    seed_skill(ws.lib, "docker", "Docker skill")
    expect(scan_library(ws, binary).returncode == 0, "sync fixture scan succeeds", failures)
    first = ws.run(binary, "pick", "--targets", "claude", "skill:docker")
    expect(first.returncode == 0, f"sync fixture pick succeeds: {first.stdout}{first.stderr}", failures)

    frozen = ws.run(binary, "sync", "--frozen")
    expect(frozen.returncode == 0, f"sync --frozen passes on a clean lockfile: {frozen.stdout}{frozen.stderr}", failures)
    expect("ok: synced" in frozen.stdout, "sync --frozen reports ok: synced", failures)

    # Drift: declare a new dependency without updating the lockfile.
    # Insert it as a sibling of the existing apm: list item (the pick wrote
    # the local skill as an absolute-path entry under dependencies.apm).
    manifest = ws.proj / "apm.yml"
    lines = manifest.read_text().splitlines(keepends=True)
    inserted = False
    for index, line in enumerate(lines):
        if line.startswith("  apm:") and line.strip() != "apm: []":
            lines.insert(index + 1, "    - git: example/extra\n")
            inserted = True
            break
    if not inserted:
        lines.append("dependencies:\n  apm:\n    - git: example/extra\n")
    write_text(manifest, "".join(lines))
    expect("example/extra" in manifest.read_text(), "drift fixture adds a dependency to apm.yml", failures)

    drifted = ws.run(binary, "sync", "--frozen")
    expect(drifted.returncode != 0, f"sync --frozen fails on lockfile drift (got {drifted.returncode})", failures)
    expect(
        "out of sync" in (drifted.stdout + drifted.stderr).lower(),
        "sync --frozen explains the lockfile drift",
        failures,
    )


def main() -> None:
    binary = sys.argv[1]
    apm_bin = find_apm_bin((1, 0, 2))
    base = pathlib.Path(tempfile.mkdtemp(prefix="instill-ahq14-group2-"))
    failures: list[str] = []
    try:
        check_skill_repo_add(binary, base, apm_bin, failures)
        check_skill_repo_update(binary, base, apm_bin, failures)
        check_skill_repo_update_pty_decline(binary, base, apm_bin, failures)
        check_plugin_marketplace(binary, base, apm_bin, failures)
        check_sync_frozen(binary, base, apm_bin, failures)
    finally:
        shutil.rmtree(base, ignore_errors=True)
    sys.exit(1 if failures else 0)


if __name__ == "__main__":
    main()
