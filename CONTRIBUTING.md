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

Run `task ci` before pushing. It starts with `task secrets`, which uses Go
to run [the same Gitleaks version as CI](.gitleaks-version). Gitleaks scans
working files, staged changes and history reachable from `HEAD`. The required
Secret scan has full history even when your checkout is shallow.

| What changed | Command |
|---|---|
| Go code (`cmd/`, `internal/`) | `task ci` for Gitleaks, formatting, vet, race tests, the Lambda build and govulncheck |
| OpenTofu (`infra/`) | [Format, validate and test both roots](infra/README.md#commands), then run the [OpenTofu scans](#opentofu-scans) |
| Host template, host and operator scripts, or tests (`host/`, `infra/templates/`, `scripts/`, `tests/`) | `python3 -m unittest discover -s tests -v` and the [rendered host checks](docs/host-contract.md#check-a-change-offline) |
| Deploy script | `shellcheck scripts/deploy.sh` |
| Workflows (`.github/`) | `actionlint`, `zizmor --offline --strict-collection --persona pedantic .github` and `python3 tests/check_secret_scan.py` |

Use Go 1.27.5 or newer, [Task](https://taskfile.dev) 3.x and the [project-pinned OpenTofu CLI](infra/README.md#commands).

## OpenTofu scans

The required **OpenTofu checks** job runs TFLint 0.66.0 with the
[AWS rules](.tflint.hcl) and Trivy 0.77.0 with its bundled checks. Run
these from the repository root without AWS credentials.

```sh
tflint --init
tflint --chdir=infra --config="$PWD/.tflint.hcl"
tflint --chdir=infra/bootstrap --config="$PWD/.tflint.hcl"
trivy config --misconfig-scanners terraform --skip-check-update --disable-telemetry infra
```

Trivy scans `infra/` recursively. CI checks that both roots appear in the
report and compares each file, rule and resource with the
[recorded findings](tests/trivy-baseline.txt). Remove a row when you fix
its finding. Explain any addition in review. A matching rule on a different
resource still fails the check.

The recorded baseline covers these choices across `infra/` and
`infra/bootstrap/`:

- AWS-0017, AWS-0027 and AWS-0132 flag the lack of customer-managed keys
  for controller logs, the encrypted data volume, the SSE-S3 state bucket
  and the SSE-S3 party bucket.
- AWS-0066 flags both controllers without X-Ray tracing. They use CloudWatch
  logs and alarms. AWS-0089 flags the state and party buckets without access
  logging. AWS-0090 flags the party bucket without versioning; it intentionally
  replaces one current export per world ([party storage](infra/README.md#party-storage)).
- AWS-0104 flags outbound IPv4 access for package updates, Systems Manager,
  S3 and certificate renewal. The host restricts inbound traffic to HTTP and HTTPS.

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
