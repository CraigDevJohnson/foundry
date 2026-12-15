# Contributing

foundry is Craig's personal project: the tools that run his hosted Foundry
Virtual Tabletop game. Read the [README](README.md) and the
[glossary](CONTEXT.md) first.

## How changes land

1. Branch from `main` (fork first if you can't push here).
2. Make the change and run the checks below.
3. Open a pull request against `main`. The pull request template asks for the
   checks you ran and whether a Deploy run is needed afterwards. Add a line
   to [CHANGELOG.md](CHANGELOG.md) for a change worth telling someone about.
4. Codex reviews pull requests (on a Dependabot pull request, ask with
   `@codex review`). Resolve every review thread.
5. `main` takes changes only through pull requests, with linear history: use a
   squash merge. The Secret scan, Workflow security, Go checks, OpenTofu
   checks and Offline lifecycle and templates checks must pass, and the branch
   must be up to date with `main`.

## Checks

Run these before you push. CI runs the same ones.

| What changed | Command |
|---|---|
| Go code (`cmd/`, `internal/`) | `task ci` (formatting, vet, race tests, the Lambda build and govulncheck) |
| OpenTofu (`infra/`) | `tofu fmt -check -recursive infra`, then `init -backend=false -input=false -lockfile=readonly`, `validate` and `test` in `infra` and `infra/bootstrap` |
| Host template, host and operator scripts, or tests (`host/`, `infra/templates/`, `scripts/`, `tests/`) | `python3 -m unittest discover -s tests -v` and the [rendered host checks](docs/host-contract.md#check-a-change-offline) |
| Workflows (`.github/`) | The Security workflow runs Gitleaks, actionlint and zizmor |

Use Go 1.27.5 or newer, [Task](https://taskfile.dev) 3.x and the [project-pinned OpenTofu CLI](infra/README.md#commands).

## Changes that reach AWS

Merging a pull request changes nothing in AWS. Changes to the `infra` root
reach AWS through the Deploy workflow, which Craig starts and approves, and
which applies only the plan he read
([ADR 0007](docs/adr/0007-deploy-from-github-actions.md)). Craig applies the
rest by hand with `workloads-admin`: `infra/bootstrap`, and changes to
`foundry-host`, `foundry-dlm`, the snapshot policy and the state bucket's
settings, which the deploy role can't make. Read
[infra/README.md](infra/README.md) before you run a plan.

## Commit messages and pull request titles

Use [Conventional Commits](https://www.conventionalcommits.org/): a type, an
optional scope, then a short summary in the imperative that says what changes,
for example `feat(host): serve Foundry at https://foundry.craigdevjohnson.com
through nginx`. The types are `feat`, `fix`, `docs`, `refactor`, `test`,
`build`, `ci` and `chore`. Dependabot keeps its own `build(deps):` titles.

## Issues

Use the issue forms for bugs, feature requests and questions. New issues get
`needs-triage`. The triage labels are described in
[docs/agents/triage-labels.md](docs/agents/triage-labels.md), and `P0` to `P3`
set priority (`P0` is an emergency, such as lost world data).

## Keep out of Git

Credentials, `.env` files, OpenTofu state and plan files, Foundry worlds and
player data. Report a vulnerability through the [security policy](SECURITY.md),
not in an issue.

## Conduct

Follow the [code of conduct](CODE_OF_CONDUCT.md).
