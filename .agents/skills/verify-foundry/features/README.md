# Foundry verification map

The recipes here cover Foundry's controller. Read this index before driving, then use the matching feature file as the recipe.

## Baseline preconditions

- Run every command from the repository root. `control-foundry` means `.agents/skills/verify-foundry/scripts/control-foundry`.
- Start a run with `control-foundry launch` and wait for `Run <id> is live.`
- Run `control-foundry doctor` and require exit 0.
- The baseline stand-in host is `stopped`, with its agent online, its join page up, no stop recorded, no party export and no faults.
- The stand-in instance is `i-0123456789abcdef0` in account `123456789012`. The Member in examples is `member@example.com`. Use no real ID, address or name.
- Never send a request to port 8083 of this computer or to anything `task run` started: it acts on the real host with real credentials. Each feature file names that entry point only to say which `control-foundry` command stands for it.
- Never drive a run you did not launch. With several runs live, add `--run <id>` to every command.

## Driving conventions

- Start every recipe with `control-foundry world reset`. It returns the stand-in host to the baseline and starts the count that `expect --calls`, `--log` and `--never-logged` read from.
- Treat every command as literal. Keep the quotes as written.
- `control-foundry request` is the local port, the way an operator's curl reaches the controller. `control-foundry invoke` is Lambda, the way The Lobby's site reaches it. They are separate entry points. `control-foundry idle-check` is the third: the event that the `foundry-idle-stop` rule sends.
- A `request`, an `invoke` or an `idle-check` exits 0 whatever the answer, unless it carries `--expect-...` options. Every one in a recipe carries them. They check that one exchange: the answer, the AWS calls the controller made for it and the log lines it wrote for it. The command exits 1 when one does not hold.
- An expectation that is empty or has an empty part, names no AWS operation or check the helper knows, or is given twice where only one can hold, is refused with exit status 2: it would check nothing.
- `control-foundry world ...` sets what EC2, Systems Manager and S3 report. Each recipe says which real event a world change stands for.
- `control-foundry doctor` and the read behind an `expect` are the helper's own reads. They set off no world change that waits for a call (`--after`), and `expect --calls`, `--log` and `--never-logged` leave them out.
- Run curl and controller configuration checks through `control-foundry cli '...'` in single quotes so the helper's shell expands `$VF_URL` and `$VF_CONTROLLER`.
- Time rules are reached with `--launched-ago`, `--requested-ago` and `world idle-since`. Never wait for one.

## Proof and skip reporting

- Run the check under **Check before** first and require exit 1. Do the action. Run the check under **Check after** and require exit 0.
- In every other bullet the `request`, `invoke` or `idle-check` is checked by its own `--expect-...` options: that step shows the answer was given. Where an `expect` follows, it reads back what was left behind. It asks for a sign only the step before it leaves, such as the `stop` log line with its outcome, so it exits 1 before that step. To show that, run it once before the step with `before` added to its label. A bullet says so when its `expect` is also true beforehand.
- An absence alone proves nothing: `SendCommand=0` and `--never-logged` are true when nothing was asked. Keep them beside the request's `--expect-status`, never instead of it.
- Capture the user action and the resulting state, not only the last answer.
- Controller proof is the action's step (the request, the answer, the controller's log lines and the AWS calls it made) and the `expect` step (the status read back, and what the stand-in holds).
- For a command, keep the `cli` step with the command, stdout, stderr and exit status.
- Put the sub-feature ID in `--label` on every `request`, `invoke`, `idle-check`, `expect` and `cli`, such as `--label "stop-sent after"`. The label names the step's file and its row in `summary.md`.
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

- [Host status](./host-status.md) checks every state of `GET /server` on both entry points, the open world, the join page probe, missing hosts and other routes. Only `GET /admin/server` reports the last run of a stopped host.
- [Start session](./start-session.md) covers `POST /server/start` on both entry points: the start, nothing to start, the refusals, a start that someone else made first, and who asked.
- [End session](./end-session.md) covers `POST /server/stop` on both entry points: the confirmation, the stop command and its tags, the caller, the status as shutdown proceeds, refusals and a missing host.
- [Idle stop](./idle-stop.md) covers the scheduled idle check: the timer, the stop it sends after 60 minutes, what ends the timer, a look that can't tell, and `idle_stop_at` and `last_run` in `GET /admin/server`.
- [Keep on](./keep-on.md) covers `POST /server/keep-on`: the restarted 60 minutes, a stop time that has passed, the refusals, a tag that can't be written, and who may ask.
- [Party](./party.md) covers `GET /parties`, `GET /parties/{world}` and the portraits: the current export, the crop, the kept copy, a replaced export, S3 failures, and who may read.
- [The controller on your computer](./local-listener.md) covers the local port's own guards: loopback only, the Host check, cross-origin requests, and settings that stop it before it serves.

## Not mapped yet

- `cmd/plandigest` and `scripts/deploy.sh` run inside a Deploy run. `go test ./cmd/plandigest` and `tests/test_deploy_script.py` cover them with their own stand-ins.
- The Systems Manager stand-in records a stop request without executing it. Run the [offline host checks](../../../../docs/host-contract.md#check-a-change-offline) separately to test the shutdown script and the files OpenTofu renders.
