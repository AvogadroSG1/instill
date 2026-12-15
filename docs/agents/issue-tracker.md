# Issue tracker: Beads

Issues and specs for this repo live in the Beads issue tracker and are managed with the `bd` CLI.

## Conventions

- **Find ready work**: `bd ready`
- **Create an issue**: `bd create --title="..." --description="..." --type=task --priority=2 --acceptance="Given ... When ... Then ..."`; use `--parent=<id>` for a child.
- **Read an issue**: `bd show <id>`
- **Claim an issue**: `bd update <id> --claim`
- **Update an issue**: `bd update <id> --title/--description/--notes/--design`
- **Close an issue**: `bd close <id> --reason="..."`
- **Manage dependencies**: `bd dep add <issue> <depends-on>`
- **Persist project knowledge**: `bd remember --key <key> "..."`; search with `bd memories <keyword>`
- **Validate issue conventions**: `bd lint` and `bd doctor`
- **Sync tracker data**: `bd dolt push`

Use non-interactive `bd` commands. Do not create parallel markdown issue files or use GitHub/GitLab issue commands for this repository.

## When a skill says "publish to the issue tracker"

Create a Beads issue with a useful title, description, type, priority, and Given/When/Then `--acceptance` criteria. Use `--parent=<id>` for child Work Items.

## When a skill says "fetch the relevant ticket"

Run `bd show <id>`.

## Pull requests

Beads tracks issues; GitHub hosts code and pull requests. Pull requests are not a separate triage input surface.

## Wayfinding operations

Create an epic labelled `wayfinder:map` for the destination, notes, decisions, and fog. Create child issues with `--parent=<map-id>` and `wayfinder:<type>` labels (`research`, `prototype`, `grilling`, or `task`). Use `bd dep add <issue> <depends-on>` for blockers. Find the frontier with `bd ready --parent <map-id> --unassigned --json`, claim a ticket with `bd update <id> --claim`, and close it with a reason when resolved or out of scope. Update the map with decisions and remaining fog.

## Execution Handoff

When a map reaches its destination, offer `/to-spec` → `/to-tickets`. Once an Execution Epic and its child Work Items are published, or a standalone parentless Work Item has Given/When/Then `--acceptance`, explicitly ask the user whether to apply `kandev:ready` to the epic or standalone item. Only apply it with their agreement. `ready-for-agent` is applied automatically by planning skills and is distinct from `kandev:ready`; it does not authorize dispatch.
