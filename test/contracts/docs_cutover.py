#!/usr/bin/env python3
"""RED contracts for the APM-first Pi/OMP documentation cutover (instill-ahq.17).

Pins the shipped documentation state: a pure-vocabulary root GLOSSARY.md,
supersession headers on ADRs 0001/0008/0009, new ADRs 0011 (APM 1.0.2+
delegation & Pi/OMP targeting / MCP split) and 0012 (Pi/OMP extension &
hook ownership), and CONTEXT.md / README.md / CHANGELOG.md / llms.txt /
instill skill docs that reflect the shipped CLI, version floors, and
workflows. No binary is needed; argv[1] (the built instill) is ignored.
"""

import pathlib
import re
import sys

ROOT = pathlib.Path(__file__).resolve().parent.parent.parent

failures: list[str] = []


def check(condition: bool, message: str) -> None:
    if not condition:
        failures.append(message)


def read(relpath: str) -> str:
    path = ROOT / relpath
    check(path.is_file(), f"{relpath} exists")
    return path.read_text(encoding="utf-8") if path.is_file() else ""


def contains(text: str, needle: str, where: str) -> None:
    check(needle in text, f"{where} contains {needle!r}")


def not_contains(text: str, needle: str, where: str) -> None:
    check(needle not in text, f"{where} does not contain stale {needle!r}")


# --- GLOSSARY.md: pure domain vocabulary, zero implementation details -------
glossary = read("GLOSSARY.md")
for term in (
    "Library", "Library entry", "Skill", "Plugin", "MCP Server", "Instruction",
    "Plugin marketplace", "Skill repository", "Project", "APM manifest",
    "Source pin", "APM lockfile", "Sync", "Extension ledger", "MCP ledger",
    "Declarative hook index",
):
    contains(glossary, f"**{term}**", "GLOSSARY.md")
for marker in ("internal/", ".go", "apm_modules", "func ", "SyncProject",
               "ReconcileOMPMCP", "VerifyOMPMCP"):
    not_contains(glossary, marker, "GLOSSARY.md (implementation detail)")

# --- CONTEXT.md aligns with the glossary and the shipped model --------------
context = read("CONTEXT.md")
for term in ("Library", "Skill", "Plugin", "MCP Server", "Instruction",
             "Plugin marketplace", "Skill repository", "Project",
             "APM manifest", "Source pin", "APM lockfile", "Sync",
             "Extension ledger", "MCP ledger", "Declarative hook index"):
    contains(context, f"**{term}**", "CONTEXT.md")
not_contains(context, "**Prompt**", "CONTEXT.md (prompt type retired)")
contains(context, "current directory", "CONTEXT.md (cwd-only discovery)")
for adr, replacement in (
    ("docs/adr/0001-manifest-as-permission-ownership-boundary.md", "0012"),
    ("docs/adr/0008-claude-and-codex-plugin-marketplaces.md", "0011"),
    ("docs/adr/0009-apm-remote-mcp-shapes-and-overwrite-verification.md", "0011"),
):
    text = read(adr)
    check(bool(re.search(r"superseded", text, re.IGNORECASE)),
          f"{adr} is marked superseded")
    contains(text, replacement, f"{adr} (points at replacement ADR)")

# --- New ADRs 0011 and 0012 --------------------------------------------------
adr11 = read("docs/adr/0011-apm-delegation-pi-omp-targeting-mcp-split.md")
for needle in ("APM 1.0.2", "x-instill.targets", "agent-skills", "--target pi",
               ".pi/mcp.json", ".omp/mcp.json", ".instill-mcp.json",
               "--only=apm", "waiver", "native pi"):
    contains(adr11, needle, "ADR 0011")

adr12 = read("docs/adr/0012-pi-omp-extension-hook-ownership.md")
for needle in (".instill-extensions.json", ".instill-hooks.json",
               "pi-omp-hooks-bridge", "add-hooks", "relative symlink",
               "copy fallback", "collision", "project-only"):
    contains(adr12, needle, "ADR 0012")

# --- README.md: floors, MCP split, clean-slate recipe, no stale claims -------
readme = read("README.md")
for needle in ("1.0.2", "1.10.0", "19.8.6", ".pi/mcp.json", ".omp/mcp.json",
               ".instill-mcp.json", "x-instill.targets", "clean-slate",
               "Breaking"):
    contains(readme, needle, "README.md")
for stale in ("pi-mcp-adapter", "prompts/catalog.csv", "pick --type prompt",
              ".claude/settings.json"):
    not_contains(readme, stale, "README.md")

# --- CHANGELOG.md: breaking changes + floors + clean-slate recipe ------------
changelog = read("CHANGELOG.md")
unreleased = changelog.split("## [Unreleased]", 1)[-1].split("\n## [", 1)[0]
for needle in ("Breaking", "1.0.2", "1.10.0", "19.8.6", ".pi/mcp.json",
               ".omp/mcp.json", "clean-slate"):
    contains(unreleased, needle, "CHANGELOG.md [Unreleased]")

# --- llms.txt ----------------------------------------------------------------
llms = read("llms.txt")
for needle in ("1.0.2", "1.10.0", "19.8.6", ".pi/mcp.json", ".omp/mcp.json",
               "x-instill.targets", "contracts-runtime"):
    contains(llms, needle, "llms.txt")
not_contains(llms, "skill|plugin|mcp|instruction|prompt", "llms.txt (prompt retired)")
not_contains(llms, "pi-mcp-adapter", "llms.txt")

# --- instill skill documentation ---------------------------------------------
skill = read(".agents/skills/instill/SKILL.md")
for needle in (".pi/mcp.json", ".omp/mcp.json", ".instill-mcp.json",
               "x-instill.targets", "1.0.2", "add-hooks"):
    contains(skill, needle, ".agents/skills/instill/SKILL.md")
not_contains(skill, "prompts/<name>/PROMPT.md", "instill SKILL.md (prompt retired)")
not_contains(skill, "pi-mcp-adapter", "instill SKILL.md")

if failures:
    print(f"{len(failures)} documentation cutover check(s) failed:")
    for failure in failures:
        print(f"  - {failure}")
    sys.exit(1)
print("Documentation cutover: all checks passed")
