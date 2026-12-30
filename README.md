# Foundry

[![CI](https://github.com/CraigDevJohnson/foundry/actions/workflows/ci.yml/badge.svg)](https://github.com/CraigDevJohnson/foundry/actions/workflows/ci.yml)
[![Security](https://github.com/CraigDevJohnson/foundry/actions/workflows/security.yml/badge.svg)](https://github.com/CraigDevJohnson/foundry/actions/workflows/security.yml)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

The management plane for Craig's hosted Foundry Virtual Tabletop (Foundry VTT)
application and the AWS EC2 instance that runs it.

Craig operates the installation for up to five concurrent users. In The Lobby,
[Foundry](https://craigdevjohnson.com/foundry) shows players the host's status
and hides the join link when the [status](docs/status-api.md#the-open-world)
confirms that no game is open. Members with
[admin access](CONTEXT.md#operator) also see **Start Foundry** and
**Stop Foundry** on the same status card.
The [admin status API](docs/status-api.md#get-adminserver) can report a
recent connection count. Always confirm nobody is playing before stopping.
A host that somebody forgot [stops by itself](docs/operations.md#idle-stop)
after an hour with nobody connected.

This repository owns the Foundry backend, operations, and reproducible host
and service setup. The design interview on 2026-09-08 established the
operating policy and backend architecture. The ADRs below record later changes.

## Agreed first-release scope

- View the status of the host and Foundry VTT application.
- Provide explicit Start session and End session actions: start the host for
  play or solo GM preparation, then shut Foundry down cleanly and stop the
  host. The scheduled snapshots back up the finished session.
- Back up the installation and verify that it can be recovered.
- Define how to recreate the host and service configuration. OpenTofu builds
  the host in the workloads account ([infra](infra/README.md)); Foundry moved
  to it on 2026-09-29 instead of adopting the old host.

## Operating priorities

- Preserve existing worlds and their data.
- Keep the game available during play; continuous availability outside play is
  not required.
- Schedule disruptive maintenance outside play.
- Take a manual snapshot of both volumes before upgrades (`task host:snapshot`).
  The manual [OS patch action](docs/operations.md#patch-amazon-linux)
  takes this snapshot pair itself. Foundry upgrades remain separate.
- Protect completed sessions with the scheduled snapshots: a finished session
  is in the next daily snapshot, up to about 24 hours later. Loss of progress
  since the last snapshot is acceptable if storage fails; recover with the
  documented restore.
- Use manual session controls. The one automatic stop is the
  [idle stop](docs/operations.md#idle-stop), after 60 minutes with nobody
  connected, which Craig added on 2026-12-24
  ([ADR 0009](docs/adr/0009-stop-a-forgotten-host-after-an-idle-hour.md)).
  A fixed start/stop schedule is outside the agreed first-release scope.
- Require confirmation that nobody will be interrupted before End session.
  The connection count does not replace it.
- If End session cannot shut Foundry down cleanly, keep the host running and
  report the failure.
- Use [Data Lifecycle Manager](infra/README.md) in us-west-2 to keep 7 daily,
  4 weekly and 6 monthly snapshots of each EBS volume so the GM can
  [restore a world](docs/operations.md#restore-from-a-snapshot) from a point
  before the last session even after about five months without play.
  Keep each manual pre-upgrade snapshot until the upgrade is verified.
  Recovery is best effort, about 24 hours. There is no recovery Region,
  cross-Region copy, vault lock or legal hold
  ([aws-design §6.2 and §9.3](https://github.com/CraigDevJohnson/aws-setup/blob/main/aws-design.md#62-foundry-game-server-repo-foundry)).
- Test a restore once after the snapshot policy is set up. There is no
  restore-drill calendar. That test passed on 2026-09-29, from a manual
  post-migration snapshot of the data volume
  ([aws-setup #30](https://github.com/CraigDevJohnson/aws-setup/issues/30)).
- Keep costs appropriate for a small personal game server. No fixed monthly cap
  has been chosen; proposals must explain any increase to the current operating
  cost.

The controller reports the host's status and starts and stops it
([status API](docs/status-api.md)). A stop, from The Lobby or from Host
control, shuts Foundry down cleanly before the host stops: that is End session.
It takes no backup of its own. Craig dropped the backup step on 2026-10-16
([#7](https://github.com/CraigDevJohnson/foundry/issues/7)), so the scheduled
snapshots hold a finished session. Foundry moved to a new host in the
workloads account on 2026-09-29 instead of adopting the old one
([move record](docs/operations.md#move-record)): `foundry.service` runs Foundry
and starts with the host, `certbot-renew.timer` is enabled and a
`certbot renew --dry-run` passed, and a restore from a snapshot was tested.
[#25](https://github.com/CraigDevJohnson/foundry/issues/25) records the
first certificate renewal, a start and stop cycle through Host control, and
the game check on 2026-10-27.
[`scripts/live-checks.py`](scripts/live-checks.py) documents those one-off
checks. For current checks, see [certificate renewal](docs/operations.md#certificate-renewal).

Players open `https://foundry.craigdevjohnson.com` with no port. On the host,
nginx answers 443 and hands requests to Foundry on 30000, which the security group
no longer opens ([ADR 0008](docs/adr/0008-serve-foundry-on-443-through-nginx-on-the-host.md),
[the reverse proxy](docs/operations.md#the-reverse-proxy)).

## Project documentation

- [Domain glossary](CONTEXT.md) defines the project's terms.
- [Operations](docs/operations.md) covers starting, stopping and
  [diagnosing the host](docs/operations.md#diagnose-the-host), DNS,
  certificate renewal, the reverse proxy, snapshots (`task host:snapshot`),
  restores, the license and the move record.
- [Hosting baseline](docs/hosting-baseline.md) is historical: the old
  management-account host and related management tools as found in discovery.
- [What runs on the host](docs/host-contract.md) traces the service,
  certificate renewal and shutdown commands from OpenTofu to the host.
- [Local recovery sets](docs/local-recovery-sets.md) and
  [host adoption](docs/host-adoption.md) record earlier plans. For recovery,
  see [Restore from a snapshot](docs/operations.md#restore-from-a-snapshot).
- [First-release specification](https://github.com/CraigDevJohnson/foundry/issues/2)
  records the original scope, acceptance checks, and adoption prerequisites. It
  closed on 2026-10-16; [#25](https://github.com/CraigDevJohnson/foundry/issues/25)
  records the live checks, run on 2026-10-27.
- [Portfolio and Foundry responsibilities](docs/adr/0001-portfolio-and-foundry-responsibilities.md)
  records the management boundary. Its portfolio interface is superseded by
  [The Lobby calls the controller through a Function URL](docs/adr/0005-the-lobby-calls-the-controller-through-a-function-url.md).
- [Session-based recovery](docs/adr/0002-session-based-recovery.md) and
  [Session archive protection](docs/adr/0004-session-archive-protection.md)
  are superseded by aws-design §6.2 and §9.3 and kept as history.
- [Infrastructure](infra/README.md) describes the OpenTofu root that builds the
  host and the controller, its state, the Deploy workflow that applies it, the
  deploy role, how to rebuild the host and how to deploy the controller.
- [Deploy from GitHub Actions](docs/adr/0007-deploy-from-github-actions.md)
  records how changes reach AWS: a Deploy run Craig starts and approves, which
  applies only the plan he read, as a role that can't step outside Foundry.
- [Serve Foundry on 443 through nginx on the host](docs/adr/0008-serve-foundry-on-443-through-nginx-on-the-host.md)
  records why the public address has no port: nginx on the host, not
  Cloudflare's proxy or a load balancer, and what it changed.
- [Stop a forgotten host after an idle hour](docs/adr/0009-stop-a-forgotten-host-after-an-idle-hour.md)
  records the one automatic stop and what counts as nobody using the host.
- [Name the open world in a tag of its own](docs/adr/0010-name-the-open-world-in-a-tag-of-its-own.md)
  explains how the controller can tell when no world is open.
- [Export the open world's party at shutdown](docs/adr/0011-export-the-party-at-shutdown.md)
  explains why both controllers can serve the last complete party while
  the host is off. [Party storage](infra/README.md#party-storage) lists the
  rollout steps.
- [Keep the host on for another hour](docs/adr/0012-keep-the-host-on-for-an-hour-from-the-press.md)
  explains why each press restarts the idle hour.
- [Backend architecture](docs/adr/0003-serverless-management-backend.md) records
  the Go Lambda controller direction; its notes mark the parts later replaced
  (recovery storage, invocation, and The Lobby's start and stop).
- [Status API](docs/status-api.md) covers `GET /server`, which The Lobby
  serves at `/api/foundry/server` for the player page. Foundry Admin uses
  `POST /server/start` and `POST /server/stop` to manage the host
  ([ADR 0006](docs/adr/0006-the-lobby-starts-and-stops-the-host.md)).

## Development

Use a branch and pull request for changes to `main`. Before pushing, run
`task ci`. Its first step, `task secrets`, scans working files, staged changes
and local history with Gitleaks. The Security workflow scans full history and
current files for secrets and checks GitHub Actions workflows.

Dependabot checks GitHub Actions, Go modules and the OpenTofu AWS provider (in
`infra` and `infra/bootstrap`) weekly. A provider bump changes nothing in AWS
until the next Deploy run, or Craig's next by-hand apply of `infra/bootstrap`.
Minor and patch updates merge on their own once the required checks pass
(`.github/workflows/dependabot-auto-merge.yml`); major updates, minor
updates of a 0.x dependency, and every GitHub Actions update wait for Craig's
review.

Use Node 24 and run `npm ci --prefix tests/party --ignore-scripts`, then
`npm test --prefix tests/party` for the synthetic LevelDB tests.
Run `python3 -m unittest discover -s tests -v` for the offline host and
operator checks. [Host contract](.github/workflows/host.yml) also checks
the service, timer override and scripts that OpenTofu renders for EC2 and
Systems Manager. See [Check a change offline](docs/host-contract.md#check-a-change-offline).

The controller is a Go HTTP server that reports the host's status to The
Lobby, and starts and stops the host for it. A schedule has it stop an idle
host too ([ADR 0009](docs/adr/0009-stop-a-forgotten-host-after-an-idle-hour.md)).
On Lambda it serves the site
through an `AWS_IAM` Function URL, one function per Lobby site environment
([ADR 0005](docs/adr/0005-the-lobby-calls-the-controller-through-a-function-url.md),
[ADR 0006](docs/adr/0006-the-lobby-starts-and-stops-the-host.md),
[infra/controller.tf](infra/controller.tf)); `task run` serves it on your
computer with your AWS credentials. It reads EC2, the Systems Manager agent,
Foundry's join page and the stop recorded on the host. Data Lifecycle
Manager [takes scheduled snapshots](infra/README.md). End session takes
no backup of its own ([#7](https://github.com/CraigDevJohnson/foundry/issues/7)).

Use Go 1.27.5 or newer and [Task](https://taskfile.dev) 3.x, and run `task ci`
for Gitleaks, formatting, vet, race-enabled tests, a Linux ARM64 Lambda build,
and vulnerability checks. `task build` produces `dist/bootstrap.zip`, the same
zip for the same source. See the [status reference](docs/status-api.md) for
its configuration and for running it locally.

CI checks both OpenTofu 1.12.x roots, `infra/` and `infra/bootstrap/`, without
AWS credentials. It runs formatting, validation, offline tests and
[TFLint and Trivy](CONTRIBUTING.md#opentofu-scans). Read
[infra/README.md](infra/README.md) before running a plan.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md) for how changes land, the checks to
run and how changes reach AWS, and the [code of conduct](CODE_OF_CONDUCT.md).
[CHANGELOG.md](CHANGELOG.md) lists the notable changes.

## Security

See [SECURITY.md](SECURITY.md) for private vulnerability reporting.

## License

[MIT](LICENSE).
