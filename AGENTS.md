# Agent guidance

## Project

The management plane for Craig's hosted Foundry Virtual Tabletop: a Go
controller on AWS Lambda that The Lobby calls to show the host's status and to
start and stop it (`cmd/`, `internal/`), the OpenTofu that builds the host,
the controller and the snapshots (`infra/`) and the deploy role
(`infra/bootstrap/`), the service template (`host/templates/foundry.service`),
operator scripts (`scripts/`), tests (`tests/`) and docs (`docs/`).
Read `README.md`, `CONTEXT.md` for the terms, and `CONTRIBUTING.md` for how
changes land.

## Commands

- Before pushing, run `task ci` for Gitleaks, Go formatting, vet, race tests, the Lambda build and govulncheck. `task secrets` runs Gitleaks alone. `task fmt` formats Go.
- OpenTofu: select the [pinned CLI](infra/README.md#commands), then run `tofu fmt -check -recursive infra`, then `tofu -chdir=infra init -backend=false -input=false -lockfile=readonly`, `validate` and `test`; the same three in `infra/bootstrap`. Run the [TFLint and Trivy checks](CONTRIBUTING.md#opentofu-scans).
- Host and operator scripts: `python3 -m unittest discover -s tests -v`. For the rendered service, timer and scripts, follow [Host contract](docs/host-contract.md#check-a-change-offline).
- The controller on your computer: `task run` (needs AWS read credentials).

## Rules

- AWS: CraigDevJohnson/aws-setup's `aws-design.md` and `AGENTS.md` govern. Agents may run `tofu init`, `validate`, `fmt`, `test` and `plan` without asking. Anything that can change AWS (`tofu apply`, `destroy`, `import`, `state` or `force-unlock`, or any other AWS call with an admin profile or root) needs Craig's approval of that specific change first.
- The local `aws-mcp` proxy defaults to `workloads-readonly`. Select `workloads-admin` only for the specific operation Craig approved. Verify the caller's account and role through MCP before first use and after switching profiles.
- `.claude/settings.json` asks before OpenTofu commands that can change AWS, shell commands that name an admin or root profile, and local AWS MCP calls that select `workloads-admin`. Craig's approval is required even if no prompt appears.
- Changes to `infra` reach AWS through the Deploy workflow, which Craig starts and approves. Craig applies `infra/bootstrap`, and changes to `foundry-host`, `foundry-dlm`, the snapshot policy and the state bucket's settings, by hand (`docs/adr/0007-deploy-from-github-actions.md`).
- A cloud thread (an agent session in a cloud container, not on Craig's computer) counts as a computer wherever these docs run `aws` or `tofu` from one, the by-hand applies included. It signs in with `aws sso login --sso-session identity-center --use-device-code` and posts the link and code for Craig to approve on his phone (aws-setup's `aws-design.md` §5.2). Do not ask Craig to use his own computer for a step a cloud thread can do. The approval rules above are unchanged. A cloud thread starts in a folder that holds several repos and does not rely on `.claude/settings.json`, so there those rules are the whole approval step (aws-setup's `aws-design.md` §12). `infra/README.md` and `docs/operations.md` say what a cloud thread can't do.
- Commit messages and pull request titles: Conventional Commits, such as `fix(controller): …` (see `CONTRIBUTING.md`).
- Never commit or print credentials, state or plan files, worlds or player data.

## Agent skills

### Issue tracker

Track issues and specs in GitHub Issues for `CraigDevJohnson/foundry` using `gh`. See `docs/agents/issue-tracker.md`.

### Triage labels

Use the default labels: `needs-triage`, `needs-info`, `ready-for-agent`, `ready-for-human`, and `wontfix`. See `docs/agents/triage-labels.md`.

### Domain docs

Use a single-context layout with root `CONTEXT.md` and `docs/adr/`, created when needed. See `docs/agents/domain.md`.

### Verification

Use the [verify-foundry skill](.agents/skills/verify-foundry/SKILL.md) to prove controller changes in the running program. It runs the controller against stand-ins for AWS on this computer, drives it as The Lobby and an operator do, and keeps the evidence in `.verify/`. It needs no AWS credentials. The stand-ins record shutdown requests. Use the separate host checks above to test the shutdown script itself.
