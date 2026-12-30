# Changelog

The notable changes to foundry, newest first. The repository has no tagged
releases, so changes are grouped by the month they merged to `main`, and each
entry names its pull request. Routine Dependabot updates are left out.

## Unreleased

- The Lobby can [keep an idle host on](docs/status-api.md#post-serverkeep-on)
  for another hour. Each press restarts the 60 minutes. Craig deploys both
  controllers through Deploy (refs #113).
- [Admin status](docs/status-api.md#get-adminserver) reports when a stopped
  host last ran and, when known, whether The Lobby or the idle check requested
  the stop. Only admins receive `last_run`. Craig applies
  [bootstrap before Deploy](docs/operations.md#the-last-run) (refs #112).
- After a clean shutdown the host exports the open world's party. Both
  controllers can serve the [party and small portraits](docs/status-api.md#party-reads)
  to their own site while the host is off. A failed export leaves the stop
  unchanged. [Rollout](infra/README.md#party-storage) needs the bootstrap,
  host role, Deploy and proxy steps (refs #115, #117).
- Claude Code asks when a local AWS MCP call selects `workloads-admin`.
  Routine inspection uses `workloads-readonly` by default (#116).
- Both [status routes](docs/status-api.md#the-open-world) can now say when
  Foundry is on with no game open. The optional `checks.no_world` flag lets
  The Lobby hide the join link without changing `ready` or `join_url` (#108).
- A host with no world open now [stops by itself](docs/operations.md#idle-stop)
  after 60 minutes. Foundry answers its join page with 200 then, so the idle
  check read such a host as one it couldn't tell about and never stopped it. It
  now counts a fresh `foundry:world` tag that says no world is open. The host
  has to write that tag first (refs #104), and until it does, stop such a host
  by hand (refs #106).
- [Status](docs/status-api.md#the-open-world) can name the open world by its ID,
  in `checks.world` on a `ready` host. The host publishes the ID in a second tag,
  `foundry:world`. Craig applies the host role's policy by hand, then runs the
  Deploy, then Host control **proxy** with nobody playing (refs #104).
- A visit between two idle checks, or play while the rule was off, now starts
  the [idle stop's](docs/operations.md#idle-stop) hour again. The host reports
  the last time it saw somebody connected. Run the Deploy first, then Host
  control **proxy** with nobody playing (refs #101).
- The host's [connected-user count](docs/operations.md#connected-users) reaches
  AWS. The sampler's AWS CLI stopped before any call because its unit's user
  has no home directory, so the count was never published and
  `checks.users` was always absent.
- The host [stops by itself](docs/operations.md#idle-stop) after 60 minutes
  with nobody connected, or with no world open.
  [Admin status](docs/status-api.md#get-adminserver) says when, and an alarm
  reports a check that can't tell. Craig applies `infra/bootstrap` before the
  Deploy (refs the-lobby#265).

- The controller logs the served certificate's expiry during status checks
  and warns when [renewal is due](docs/operations.md#certificate-renewal) (refs #65).

- `task host:start` and `task host:status`, and so Host control, now check
  Foundry's join page as the controller does. A redirect, an HTTP 204,
  an oversized or cut-off page, or a 503 no longer counts as Foundry being
  up, and the five-minute wait now ends on time (refs #66).

- [Admin status](docs/status-api.md#get-adminserver) can report the number
  connected to an active world. The player response omits it. Stopping
  still requires confirmation even at zero (refs #78).

- [Patch Amazon Linux](docs/operations.md#patch-amazon-linux) from Host
  control between sessions. The new manual action backs up both volumes
  before starting the host and installs the release reviewed in Git (refs #74).
- [Host contract](docs/host-contract.md) now checks the rendered Foundry
  service, renewal timer override and host scripts. The unused offline
  lifecycle and recovery tools have been removed. [Snapshot restores](docs/operations.md#restore-from-a-snapshot)
  are unchanged (refs #73).
- The controller now uses AWS's Function URL event types. This removes
  the archived API Gateway adapter and nine indirect dependencies (refs #79).
- [Diagnose](docs/operations.md#diagnose-the-host) in Host control reports
  service health, capacity, certificate renewal and installed versions
  without an interactive shell (refs #75).
- [End session](docs/operations.md#start-and-stop) now uses only systemd
  to stop Foundry. If a process outside `foundry.service` could still
  write Foundry data, the host stays on (refs #72).
- The snapshot policy keeps 6 monthly snapshots per volume so the GM can
  [restore a world](docs/operations.md#restore-from-a-snapshot) from before
  the last session after a long break (refs #70).
- Foundry [alerts](docs/operations.md#alerts) when too few snapshots
  complete, the host runs for 12 hours, or a controller fails to start the
  host, send a stop or record it (refs #69).
- The host checks whether its certificate needs renewal at boot without
  waiting for the daily timer or delaying Foundry (refs #68).
- `task host:snapshot` backs up both volumes of the stopped host before
  an upgrade. Use the printed `task host:snapshot:inspect` command to
  check the same request after an interruption (refs #63).
- Host control now repairs a numeric `proxySSL` setting to the JSON boolean
  `true` and restarts Foundry once. Omitted certificate fields alone leave
  the file and the running game untouched.

## November 2026

### Added

- Dependabot keeps the OpenTofu AWS provider up to date, and its pull requests
  carry the `dependencies` label (#36).
- Dependabot's minor and patch updates merge on their own once the checks
  pass (#40). GitHub Actions updates wait for a review (#42).
- Issue forms, a pull request template, `CONTRIBUTING.md`, a code of conduct
  and the MIT license (#35).
- This changelog.

### Changed

- The deploy role can read the state bucket's tags through S3 Control (#41).
- The operator docs cover running their steps from a cloud thread, not only
  from Craig's computer (#45).

### Security

- The controller builds with Go 1.27.4 for the `net/http` fix in
  GO-2026-6859 (#43).

## October 2026

### Added

- Foundry is served at https://foundry.craigdevjohnson.com through nginx on
  the host (#32, #33).
- The Lobby can start and stop the host, and changes to `infra` deploy from
  GitHub Actions (#23).
- The controller serves the host's status to The Lobby through a Function
  URL (#22).
- The host can be started and stopped from Task and from GitHub Actions (#21).
- A live-checks script, and the record of the 2026-10-27 live checks (#28,
  #29).

### Changed

- End session is the clean stop, and a missed certificate renewal is caught
  up (#26).
- A Taskfile replaces the Makefile (#20).

## September 2026

### Added

- The first OpenTofu root: snapshots through Data Lifecycle Manager and a
  least-privilege host role (#16).
- The host in the workloads account, with its transfer path and snapshots
  (#17).
- Operations docs (#18).
- Offline Foundry recovery sets (#15).
- A reproducible host setup and a guarded service lifecycle (#12).
- The read-only status controller (#11).
- The purpose and operating policy of the management plane (#3).

### Changed

- Session archives follow the three-copy recovery policy (#13).

### Removed

- The copies of the host in the management account (#18).
