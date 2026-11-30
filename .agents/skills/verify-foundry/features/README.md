# Foundry verification map

This directory is the maintained source for verifying the user-facing behavior of Foundry's management plane. Read this index before driving, then use the matching feature file as the recipe.

## Baseline preconditions

- Run every command from the repository root. `control-foundry` means `.agents/skills/verify-foundry/scripts/control-foundry`.
- Start a run with `control-foundry launch` and wait for `Run <id> is live.`
- Run `control-foundry doctor` and require exit 0.
- The baseline stand-in host is `stopped`, with its agent online, its join page up, no stop recorded and no faults.
- The stand-in instance is `i-0123456789abcdef0` in account `123456789012`. The Member in examples is `member@example.com`. Use no real ID, address or name.
- Never send a request to port 8083 of this computer or to anything `task run` started: it acts on the real host with real credentials. Each feature file names that entry point only to say which `control-foundry` command stands for it.
- Never drive a run you did not launch. With several runs live, add `--run <id>` to every command.

## Driving conventions

- Start every recipe with `control-foundry world reset`. It returns the stand-in host to the baseline and starts the count that `expect --calls`, `--log` and `--never-logged` read from.
- Treat every command as literal. Keep the quotes as written.
- `control-foundry request` is the local port, the way an operator's curl reaches the controller. `control-foundry invoke` is Lambda, the way The Lobby's site reaches it. They are separate entry points.
- A `request` or an `invoke` exits 0 whatever the answer, unless it carries `--expect-...` options. Every one in a recipe carries them. They check that one exchange: the answer, the AWS calls the controller made for it and the log lines it wrote for it. The command exits 1 when one does not hold. The same goes for `tree` and its `--expect...` options.
- An expectation that is empty or has an empty part, names no AWS operation or check the helper knows, or is given twice where only one can hold, is refused with exit status 2: it would check nothing.
- `control-foundry world ...` sets what EC2 and Systems Manager report. Each recipe says which real event a world change stands for.
- `control-foundry doctor` and the read behind an `expect` are the helper's own reads. They set off no world change that waits for a call (`--after`), and `expect --calls`, `--log` and `--never-logged` leave them out.
- Run host tooling through `control-foundry cli '...'`, in single quotes, so the helper's shell fills in `$VF_SCRATCH` and the other variables.
- Time rules are reached with `--launched-ago` and `--requested-ago`. Never wait for one.

## Proof and skip reporting

- Run the check under **Check before** first and require exit 1. Do the action. Run the check under **Check after** and require exit 0.
- In every other bullet the `request` or `invoke` is checked by its own `--expect-...` options: that step shows the answer was given. Where an `expect` follows, it reads back what was left behind. It asks for a sign only the step before it leaves, such as the `stop` log line with its outcome, so it exits 1 before that step. To show that, run it once before the step with `before` added to its label. A bullet says so when its `expect` is also true beforehand.
- An absence alone proves nothing: `SendCommand=0` and `--never-logged` are true when nothing was asked. Keep them beside the request's `--expect-status`, never instead of it.
- Capture the user action and the resulting state, not only the last answer.
- Controller proof is the action's step (the request, the answer, the controller's log lines and the AWS calls it made) and the `expect` step (the status read back, and what the stand-in holds).
- Command proof is the `cli` step (the command, stdout, stderr and exit status) and, where a command writes a tree, a `tree` step that checks the files, modes and links it wrote.
- Put the sub-feature ID in `--label` on every `request`, `invoke`, `expect`, `cli` and `tree`, such as `--label "stop-sent after"`. The label names the step's file and its row in `summary.md`.
- Finish with `control-foundry evidence`, then `control-foundry cleanup`, and check that `.verify/<run id>/summary.md` is still there.
- Report an unreachable path with the command you tried and the precondition that was missing.
- Do not report an entry point as verified through the other one.
- Do not claim anything listed under `Not covered` in `../SKILL.md`. Say it needs a live system.

## Feature entry contract

Each feature file starts with an H1 title and one paragraph describing the user-visible behavior. It then uses exactly four H2 sections in this order.

1. `Sub-features` lists short IDs with one line for each behavior.
2. `How to get to it (user POV)` lists every user entry point.
3. `Driving it with control-foundry` starts with `Preconditions:` and uses labeled bullets that pair each user action with an exact command and observable result.
4. `Gotchas` lists traps that can waste or invalidate a verification run.

Keep implementation details out of the map. Name only user paths, stable handles, required state, commands, and observable proof.

## Features

- [Host status](./host-status.md) covers `GET /server` on both entry points: every state, the checks, the join page probe, a missing host and the other routes.
- [Start session](./start-session.md) covers `POST /server/start` on both entry points: the start, nothing to start, the refusals, a start that someone else made first, and who asked.
- [End session](./end-session.md) covers `POST /server/stop` on both entry points: the confirmation, the stop command and its record, how the status follows it, the refusals, a missing host, and who asked.
- [The controller on your computer](./local-listener.md) covers the local port's own guards: loopback only, the Host check, cross-origin requests, and settings that stop it before it serves.
- [Render an installation tree](./render.md) covers `host/render.py`: the tree it writes and each case it refuses.
- [Local recovery sets](./recovery-sets.md) covers `host/recovery.py verify` and `materialize`: a good set, the rebuilt source, and each case they refuse.

## Not mapped yet

- `cmd/plandigest` and `scripts/deploy.sh` run inside a Deploy run. `go test ./cmd/plandigest` and `tests/test_deploy_script.py` cover them with their own stand-ins.
- `foundry-host` needs root on the host with systemd. Only its help and its refusal off the host can be driven here; `tests/test_host.py` simulates the rest.
