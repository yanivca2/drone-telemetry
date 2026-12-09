# How to work in this repo

## Where things are
- The plan is `docs/IMPLEMENTATION_PLAN.md`. It defines the ORDER of work.
- The design docs in `docs/design/` define WHAT to build:
  - `01-high-level-design.md`: contracts, identity and ordering rules, failure modes, deployment
  - `02-edge-layer.md`: kernel bridge, agent pipeline, simulator, scenarios
  - `03-central-server.md`: ingestion, shards, presence, alerts, commands, WebSocket, REST
  - `04-data-layer.md`: schema, write and read paths, retention, seed data
  - `05-web-dashboard.md`: Fleet Dashboard, live log view, Drone Inspector
- In the design docs, the word "Doc" in a sentence is a link to another design doc; use the list above to find it. Lines like "[embedded content: …]" mark a diagram that isn't included; the surrounding text describes it.

## Working rules
- Work on the FIRST unticked task (`- [ ]`) in the plan only, unless I name another one.
- For each task: implement it, write its tests, and run `make check` (lint, and every test with coverage, side by side). While iterating, run just the touched packages' tests. For tasks tagged [E2E], also run `make up` and the task's "Done when" check, and add the drill to `make e2e`; `make e2e-quick` is fine while iterating, but run the full `make e2e` before the commit.
- The full `make e2e` (about 6 minutes) is required only (a) before committing a task tagged [E2E], and (b) for an epic's "Epic done when" check. For any other change that affects the running stack, run `make up`, then only the affected drills and browser specs with `make e2e-only DRILLS="..." SPECS="..."` (tests/e2e/README.md says which to pick). `make e2e-quick` stays the iteration tool for [E2E] tasks.
- Write tests of every kind that applies to the change (see "Testing strategy" in the plan): unit, property or fuzz, component, integration, contract, end-to-end. Aim to cover every branch of new code.
- From E0.8 on, coverage (part of `make check`) must not drop below `coverage/floor.txt`. When coverage goes up, raise the floor in the same commit.
- In the SAME commit, change that task's `- [ ]` to `- [x]` in `docs/IMPLEMENTATION_PLAN.md`.
- Use the commit message the task suggests (Conventional Commits).
- When an epic's last task is done, run its "Epic done when" check and report the result.
- The "Requirement coverage" checklist at the end of the plan is ticked only during task E14.5.
- Every limit or timeout the design docs mention is an environment variable with the documented default. Never hard-code them.
- If a design doc is unclear or conflicts with the plan, stop and ask me. Don't guess.
- Stop after one task and summarise what changed, so I can review it before the next one.