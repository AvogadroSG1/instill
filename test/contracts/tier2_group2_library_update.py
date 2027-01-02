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

        before_dry = snapshot_tree(ws.lib)
        dry = ws.run(binary, "library", "update", "skill-repo", "ai_support", "--dry-run")
        expect(dry.returncode == 0, f"non-TTY --dry-run exits 0 (got {dry.returncode}: {dry.stdout}{dry.stderr})", failures)
        expect(
            "update skill-repo ai_support:" in dry.stdout and "commit(s) between" in dry.stdout,
            f"non-TTY --dry-run prints diff-review summary on stdout (got: {dry.stdout!r})",
            failures,
        )
        expect(snapshot_tree(ws.lib) == before_dry, "non-TTY --dry-run leaves library untouched", failures)

        dry_yes = ws.run(binary, "library", "update", "skill-repo", "ai_support", "--dry-run", "--yes")
        expect(dry_yes.returncode == 0, f"--dry-run --yes exits 0 (got {dry_yes.returncode})", failures)
        expect(
            "update skill-repo ai_support:" in dry_yes.stdout,
            f"--dry-run --yes still prints diff-review summary on stdout (got: {dry_yes.stdout!r})",
            failures,
        )
        expect(snapshot_tree(ws.lib) == before_dry, "--dry-run --yes leaves library untouched", failures)

        pty_dry = PtySession(
            [binary, "library", "update", "skill-repo", "ai_support", "--dry-run"],
            ws.proj,
            ws.env(),
            timeout=30,
        )
        pty_rc, pty_text = pty_dry.finish()
        expect(pty_rc == 0, f"TTY --dry-run exits 0 without input (got {pty_rc}: {pty_text!r})", failures)
        expect("update skill-repo ai_support:" in pty_text, f"TTY --dry-run shows review summary (got {pty_text!r})", failures)
        expect("Update Library pin? [y/N]" not in pty_text, f"TTY --dry-run never prompts (got {pty_text!r})", failures)
        expect(snapshot_tree(ws.lib) == before_dry, "TTY --dry-run leaves library untouched", failures)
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


def check_kxn7_branch_tracking_ancestry_and_multicommit(
    binary: str, base: pathlib.Path, apm_bin: str, failures: list[str]
) -> None:
    ws = make_workspace(base, "kxn7-git", apm_bin)
    fixture = base / "kxn7-git"
    with GitDaemon(fixture / "repos") as daemon:
        bare = fixture / "repos" / "multi.git"
        init_bare(bare)
        work = fixture / "work" / "multi"
        init_work(work)
        git_run(work, "remote", "add", "origin", str(bare))
        write_text(work / "skills" / "docker" / "SKILL.md", "---\nname: docker\ndescription: Docker v1\n---\n# v1\n")
        write_text(work / "skills" / "eks" / "SKILL.md", "---\nname: eks\ndescription: EKS v1\n---\n# v1\n")
        sha_v1 = commit_all(work, "base: initial skills")
        push_origin(work)

        # Create release branch at v1, advance main to a different commit so origin/HEAD != release.
        git_run(work, "checkout", "-b", "release")
        write_text(work / "skills" / "eks" / "SKILL.md", "---\nname: eks\ndescription: EKS rel0\n---\n# rel0\n")
        sha_rel0 = commit_all(work, "rel-0: start release branch")
        git_run(work, "push", "-u", "origin", "release")

        git_run(work, "checkout", "main")
        write_text(work / "skills" / "docker" / "SKILL.md", "---\nname: docker\ndescription: Docker main2\n---\n# main2\n")
        commit_all(work, "main-only: advance default branch")
        push_origin(work)

        # 1. Explicit non-tip, untagged ancestor 40-char SHA pin must be accepted by library add.
        add_anc = ws.run(
            binary, "library", "add", "--type", "skill", "--repository", daemon.url("multi"), "--path", "skills/docker", "--ref", sha_v1
        )
        expect(
            add_anc.returncode == 0,
            f"library add accepts non-tip ancestor SHA {sha_v1[:8]} (got {add_anc.returncode}: {add_anc.stdout}{add_anc.stderr})",
            failures,
        )

        # Now push a same-named tag at a different SHA to ensure branch precedence over tag.
        git_run(work, "tag", "release", sha_v1)
        git_run(work, "push", "origin", "refs/tags/release")

        # 2. --ref release persists branch:release and tracks release across updates (not main or tag).
        add_rel = ws.run(
            binary, "library", "add", "--type", "skill", "--repository", daemon.url("multi"), "--path", "skills/eks", "--ref", "release"
        )
        expect(
            add_rel.returncode == 0,
            f"library add --ref release succeeds (got {add_rel.returncode}: {add_rel.stdout}{add_rel.stderr})",
            failures,
        )
        rows = read_csv_rows(ws.lib / "skills" / "catalog.csv") if (ws.lib / "skills" / "catalog.csv").exists() else []
        eks_row = next((r for r in rows if r.get("path") == "skills/eks"), None)
        expect(eks_row is not None, f"eks row recorded in catalog (got {rows!r})", failures)
        eks_name = eks_row["name"] if eks_row else "eks"
        if eks_row is not None:
            expect(eks_row["ref"] == sha_rel0, "eks pins release tip sha", failures)
            tracking = eks_row.get("ref_tracking") or ((eks_row.get(None) or [""])[0])
            expect(
                tracking == "branch:release",
                f"eks persists ref_tracking=branch:release (got {tracking!r})",
                failures,
            )

        # Advance release by 3 commits so old..new has 3 commits.
        git_run(work, "checkout", "release")
        for idx in (1, 2, 3):
            write_text(work / "skills" / "eks" / "SKILL.md", f"---\nname: eks\ndescription: EKS rel{idx}\n---\n# rel{idx}\n")
            sha_rel_tip = commit_all(work, f"rel-{idx}: commit {idx} on release")
        git_run(work, "push", "origin", "refs/heads/release")

        before = snapshot_tree(ws.lib)
        dry = ws.run(binary, "library", "update", "--type", "skill", "--name", eks_name, "--dry-run")
        expect(dry.returncode == 0, f"skill --dry-run exits 0 (got {dry.returncode}: {dry.stdout}{dry.stderr})", failures)
        expect("3 commit(s)" in dry.stdout, f"multi-commit update reports 3 commits (got:\n{dry.stdout})", failures)
        for subj in ("rel-1: commit 1 on release", "rel-2: commit 2 on release", "rel-3: commit 3 on release"):
            expect(subj in dry.stdout, f"multi-commit update lists subject {subj!r} (got:\n{dry.stdout})", failures)
        expect(snapshot_tree(ws.lib) == before, "skill --dry-run writes nothing", failures)

        upd = ws.run(binary, "library", "update", "--type", "skill", "--name", eks_name, "--yes")
        expect(upd.returncode == 0, f"skill update --yes succeeds (got {upd.returncode}: {upd.stdout}{upd.stderr})", failures)
        rows_after = {r["name"]: r for r in read_csv_rows(ws.lib / "skills" / "catalog.csv")} if (ws.lib / "skills" / "catalog.csv").exists() else {}
        expect(eks_name in rows_after, f"updated {eks_name} row remains in catalog", failures)
        if eks_name in rows_after:
            expect(
                rows_after[eks_name]["ref"] == sha_rel_tip,
                f"eks advanced along release to {sha_rel_tip[:8]} (got {rows_after[eks_name]['ref'][:8]})",
                failures,
            )
            tracking_after = rows_after[eks_name].get("ref_tracking") or ((rows_after[eks_name].get(None) or [""])[0])
            expect(
                tracking_after == "branch:release",
                f"eks kept ref_tracking=branch:release (got {tracking_after!r})",
                failures,
            )

        # Deleting refs/heads/release while refs/tags/release still exists must fail update without falling back to the tag.
        git_run(work, "push", "origin", ":refs/heads/release")
        before_deleted = snapshot_tree(ws.lib)
        del_upd = ws.run(binary, "library", "update", "--type", "skill", "--name", eks_name, "--yes")
        expect(
            del_upd.returncode != 0,
            f"update of deleted tracked branch fails even when same-named tag exists (got {del_upd.returncode}: {del_upd.stdout}{del_upd.stderr})",
            failures,
        )
        expect(snapshot_tree(ws.lib) == before_deleted, "failed deleted-branch update leaves library untouched", failures)


def check_kxn8_marketplace_skill_repo_and_cross_type(
    binary: str, base: pathlib.Path, apm_bin: str, failures: list[str]
) -> None:
    # 1. Recategorizing a marketplace plugin preserves atomic membership & curated category across update
    ws_cat = make_workspace(base, "kxn8-mkt-cat", apm_bin)
    fix_cat = base / "kxn8-mkt-cat-repos"
    with GitDaemon(fix_cat / "repos") as daemon:
        work, _sha1 = build_marketplace(fix_cat, daemon)
        add_res = ws_cat.run(binary, "library", "add", "plugin-marketplace", daemon.url("mkt"))
        expect(add_res.returncode == 0, f"kxn8 mkt add succeeds: {add_res.stdout}{add_res.stderr}", failures)
        import csv
        cat_path = ws_cat.lib / "plugins" / "catalog.csv"
        with cat_path.open(newline="") as fh:
            raw_rows = list(csv.reader(fh))
        cat_idx = raw_rows[0].index("category")
        name_idx = raw_rows[0].index("name")
        for row in raw_rows[1:]:
            if row[name_idx] == "acme/docker":
                row[cat_idx] = "containers"
        with cat_path.open("w", newline="") as fh:
            writer = csv.writer(fh, lineterminator="\n")
            writer.writerows(raw_rows)
        write_text(
            work / "plugins" / "docker" / ".claude-plugin" / "plugin.json",
            json.dumps({"name": "docker", "version": "2.0.0", "description": "Docker plugin v2"}),
        )
        sha2 = commit_all(work, "v2: bump docker plugin")
        push_origin(work)
        upd = ws_cat.run(binary, "library", "update", "--all", "--yes")
        expect(upd.returncode == 0, f"kxn8 mkt update --all succeeds: {upd.stdout}{upd.stderr}", failures)
        rows = {r["name"]: r for r in read_csv_rows(cat_path)}
        expect("acme/docker" in rows, "kxn8 recategorized acme/docker survives marketplace update", failures)
        if "acme/docker" in rows:
            expect(
                rows["acme/docker"]["ref"] == sha2,
                f"kxn8 recategorized acme/docker updated to v2 sha (got {rows['acme/docker']['ref']!r}, want {sha2!r})",
                failures,
            )
            expect(
                rows["acme/docker"]["category"] == "containers",
                f"kxn8 curated category preserved across update (got {rows['acme/docker']['category']!r})",
                failures,
            )

    # 2. Codex-only .codex-plugin/plugin.json bundle without APM-installable manifest is skipped and reported
    ws_codex = make_workspace(base, "kxn8-codex-skip", apm_bin)
    fix_codex = base / "kxn8-codex-repos"
    with GitDaemon(fix_codex / "repos") as daemon:
        bare = fix_codex / "repos" / "codex-mkt.git"
        init_bare(bare)
        work = fix_codex / "work" / "codex-mkt"
        init_work(work)
        git_run(work, "remote", "add", "origin", str(bare))
        write_text(
            work / ".agents" / "plugins" / "marketplace.json",
            json.dumps(
                {
                    "name": "codex-pack",
                    "plugins": [
                        {"name": "installable", "source": {"source": "local", "path": "./plugins/installable"}},
                        {"name": "codex-only", "source": {"source": "local", "path": "./plugins/codex-only"}},
                    ],
                }
            ),
        )
        write_text(
            work / "plugins" / "installable" / ".codex-plugin" / "plugin.json",
            json.dumps({"name": "installable", "description": "Has SKILL.md"}),
        )
        write_text(
            work / "plugins" / "installable" / "SKILL.md",
            "---\nname: installable\ndescription: APM installable\n---\n",
        )
        write_text(
            work / "plugins" / "codex-only" / ".codex-plugin" / "plugin.json",
            json.dumps({"name": "codex-only", "description": "Codex only metadata"}),
        )
        commit_all(work, "v1: codex marketplace")
        push_origin(work)
        res = ws_codex.run(binary, "library", "add", "plugin-marketplace", daemon.url("codex-mkt"))
        expect(res.returncode == 0, f"kxn8 codex marketplace add succeeds: {res.stdout}{res.stderr}", failures)
        rows = {r["name"]: r for r in read_csv_rows(ws_codex.lib / "plugins" / "catalog.csv")}
        expect("codex-pack/installable" in rows, "kxn8 installable codex bundle cataloged", failures)
        expect("codex-pack/codex-only" not in rows, "kxn8 codex-only bundle skipped from catalog", failures)
        combined = (res.stdout + res.stderr).lower()
        expect(
            "codex-only" in combined and "skip" in combined,
            f"kxn8 codex-only bundle skip reported (got:\n{res.stdout}{res.stderr})",
            failures,
        )

    # 3. skill-repo stops descending at root SKILL.md and excludes vendor/ by default
    ws_sr = make_workspace(base, "kxn8-skill-repo", apm_bin)
    fix_sr = base / "kxn8-skill-repo-repos"
    with GitDaemon(fix_sr / "repos") as daemon:
        # Repo A: root SKILL.md + nested SKILL.md
        bare_a = fix_sr / "repos" / "root-skill.git"
        init_bare(bare_a)
        work_a = fix_sr / "work" / "root-skill"
        init_work(work_a)
        git_run(work_a, "remote", "add", "origin", str(bare_a))
        write_text(work_a / "SKILL.md", "---\nname: root-skill\ndescription: Root skill\n---\n")
        write_text(work_a / "nested" / "child" / "SKILL.md", "---\nname: nested-child\ndescription: Must not descend\n---\n")
        commit_all(work_a, "v1: root skill + nested")
        push_origin(work_a)
        res_a = ws_sr.run(binary, "library", "add", "skill-repo", daemon.url("root-skill"))
        expect(res_a.returncode == 0, f"kxn8 root-skill add succeeds: {res_a.stdout}{res_a.stderr}", failures)
        # Repo B: skills/good + vendor/vendored
        bare_b = fix_sr / "repos" / "vendor-repo.git"
        init_bare(bare_b)
        work_b = fix_sr / "work" / "vendor-repo"
        init_work(work_b)
        git_run(work_b, "remote", "add", "origin", str(bare_b))
        write_text(work_b / "good" / "SKILL.md", "---\nname: good\ndescription: Good skill\n---\n")
        write_text(work_b / "vendor" / "vendored" / "SKILL.md", "---\nname: vendored\ndescription: Excluded vendor\n---\n")
        commit_all(work_b, "v1: good + vendor")
        push_origin(work_b)
        res_b = ws_sr.run(binary, "library", "add", "skill-repo", daemon.url("vendor-repo"))
        expect(res_b.returncode == 0, f"kxn8 vendor-repo add succeeds: {res_b.stdout}{res_b.stderr}", failures)
        srows = {r["name"]: r for r in read_csv_rows(ws_sr.lib / "skills" / "catalog.csv")}
        expect(any("root-skill" in k for k in srows), f"kxn8 root skill cataloged (got {list(srows)})", failures)
        expect(not any("nested" in k for k in srows), f"kxn8 nested skill under root SKILL.md excluded (got {list(srows)})", failures)
        expect(any(k.endswith("/good") or k == "good" for k in srows), f"kxn8 good skill cataloged (got {list(srows)})", failures)
        expect(not any("vendored" in k for k in srows), f"kxn8 vendor/ skill excluded by default (got {list(srows)})", failures)

    # 4. Cross-type (host/repo, subpath) Git collision rejected
    ws_col = make_workspace(base, "kxn8-cross-type", apm_bin)
    fix_col = base / "kxn8-cross-repos"
    with GitDaemon(fix_col / "repos") as daemon:
        bare = fix_col / "repos" / "shared.git"
        init_bare(bare)
        work = fix_col / "work" / "shared"
        init_work(work)
        git_run(work, "remote", "add", "origin", str(bare))
        write_text(
            work / ".claude-plugin" / "marketplace.json",
            json.dumps({"name": "shared-mkt", "plugins": [{"name": "both", "source": "pkg/both"}]}),
        )
        write_text(work / "pkg" / "both" / "SKILL.md", "---\nname: both\ndescription: Dual skill/plugin\n---\n")
        write_text(work / "pkg" / "both" / ".claude-plugin" / "plugin.json", json.dumps({"name": "both", "version": "1.0.0"}))
        commit_all(work, "v1: shared pkg")
        push_origin(work)
        add_skill = ws_col.run(binary, "library", "add", "--type", "skill", "--repository", daemon.url("shared"), "--path", "pkg/both")
        expect(add_skill.returncode == 0, f"kxn8 add skill succeeds: {add_skill.stdout}{add_skill.stderr}", failures)
        before_col = snapshot_tree(ws_col.lib)
        add_mkt = ws_col.run(binary, "library", "add", "plugin-marketplace", daemon.url("shared"))
        expect(
            add_mkt.returncode != 0,
            f"kxn8 cross-type plugin-marketplace collision rejected (got rc={add_mkt.returncode}: {add_mkt.stdout}{add_mkt.stderr})",
            failures,
        )
        expect(snapshot_tree(ws_col.lib) == before_col, "kxn8 rejected cross-type collision leaves library untouched", failures)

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
        check_kxn7_branch_tracking_ancestry_and_multicommit(binary, base, apm_bin, failures)
        check_kxn8_marketplace_skill_repo_and_cross_type(binary, base, apm_bin, failures)
    finally:
        shutil.rmtree(base, ignore_errors=True)
    sys.exit(1 if failures else 0)


if __name__ == "__main__":
    main()
