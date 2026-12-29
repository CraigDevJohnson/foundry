# What runs on the Foundry host

[OpenTofu](../infra/host.tf) reads the [service template](../host/templates/foundry.service),
removes the old preflight command, selects `/usr/bin/node-24` and sets
`Restart=on-failure` with a five-second delay. The unit installed on the
host includes those changes.

[First boot](../infra/templates/user-data.sh) installs the unit and the
override for `certbot-renew.timer`. See [certificate renewal](operations.md#certificate-renewal)
for the boot check, daily schedule and nginx reload.

Both first boot and the **proxy** action install the
[connected-user sampler](operations.md#connected-users). Its timer runs
independently of `foundry.service`. A failed sample cannot delay start or stop.

[Host control](../Taskfile.yml) runs `foundry-shutdown` before stopping the
instance. [The controller](../infra/controller.tf) sends `foundry-stop`,
which embeds the same [shutdown script](../infra/templates/foundry-shutdown.sh)
and schedules power-off only after it succeeds. Both paths leave the host
running if a writer remains. See [Start and stop](operations.md#start-and-stop)
for how to handle a blocked stop.

The manual [OS patch](operations.md#patch-amazon-linux) takes a snapshot
pair while the host is stopped. Its `foundry-patch` command shares the
stop lock with both shutdown paths. A stop from Host control also records
its request under `/run` so a patch cannot start while EC2 is stopping
the instance. Boot clears that marker. A failed shutdown check leaves
the host on without changing packages.

## Party export

First boot and the **proxy** action install the party exporter beside
the sampler. The shutdown script captures the open world with the
sampler's local status reader. Reading the world for a stop must not
publish a sample or change the idle timer. A failed read skips the export.

The [party reader](../infra/templates/foundry-party.cjs) needs
`/usr/bin/node-24`, Foundry's bundled `classic-level` and access as
`foundry` to the data directory. It opens only a private copy of the
world's `data/actors` LevelDB directory. It reads actor records under
`!actors!` and embedded items under `!actors.items!`. After a Foundry
upgrade, check these assumptions against the
[original observations](https://github.com/CraigDevJohnson/foundry/issues/114#issuecomment-8159573787).

- `system.details.members[].uuid` on the single `party` actor gives
  the order. A character's `system.details.level.value` and the names
  of its `ancestry` and `class` items give the summary. NPCs, hazards
  and loot are excluded even if the sheet references them.
- The eidolon helper stores actor references in
  `flags.pf2e-eidolon-helper.summoner` and
  `flags.pf2e-eidolon-helper.eidolon`. A familiar can point to a
  character through `system.master.id`. An item origin is insufficient
  to establish a relationship.
- A portrait must resolve under `/foundry/foundrydata/Data`, outside
  `icons/`, `systems/` and `modules/`. Reject traversal, links out of
  the data directory, web addresses and files over 12,000,000 bytes.
  Inspect PNG, JPEG and WebP signatures regardless of the extension.

The [exporter](../infra/templates/foundry-party-export.py) runs as
`/usr/local/sbin/foundry-party-export`. Its `world` command calls the
sampler's two-second status reader. Its `export` command gives
`/usr/local/sbin/foundry-party.cjs` and `/usr/bin/aws` a shared 24 seconds,
leaving time for cleanup and logging within 30 seconds. The caller keeps
the stop lock. The exporter runs both children as `foundry` and stops their
process groups on timeout, termination or hangup.

Use the host’s Python 3 and AWS CLI v2. Allow space in `/var/tmp`
for a private database copy and the complete upload. The reader closes
the file before the CLI sends it. The host needs no npm install or image
package. The controller makes the small JPEG. See
[party operations](operations.md#party-exports) for installation,
outcomes and recovery.

## Check a change offline

Run `python3 -m unittest discover -s tests -v` from the repository root.
Run as a non-root user with Bash 4 or newer so the
[shutdown tests](../tests/test_shutdown_script.py) can exercise the real
script with a synthetic process list and stand-ins for host commands.

With Node 24, run these commands from the same root. The only npm
dependencies are for tests. The suite creates disposable LevelDB worlds
and draws test portraits.

```sh
npm ci --prefix tests/party --ignore-scripts
npm test --prefix tests/party
```

On Linux, follow [Host contract](../.github/workflows/host.yml) with the
[pinned OpenTofu CLI](../infra/README.md#commands). The workflow reads
the `host_instance_settings` plan from the [mocked tests](../infra/tests/foundry.tftest.hcl).

- The extractor enforces EC2’s 16 KiB limit before it decompresses user data.
  `bash -n` checks the script. `systemd-analyze verify` checks the Foundry
  service, renewal timer override, and user sampler service and timer.
  The extractor also checks the 64 KiB limit for each Systems Manager
  document and compares the programs installed at boot and by **proxy**.
- The [party stop tests](../tests/check_party_stops.py) run both shutdown
  commands as root in a disposable container with no network. Run these
  only as shown in the workflow. They replace system commands in the
  container and compare each result with the same stop without an exporter.
- The [proxy check](../tests/check_proxy_status.py) runs a temporary nginx
  process on local Unix sockets. It checks that both HTTP and HTTPS deny
  `/api/status` while `/join` still works. It needs nginx, curl and OpenSSL.
- The stop, proxy and patch commands from Systems Manager and their
  embedded shell scripts must pass both `bash -n` and ShellCheck.
  The [patch checks](../tests/check_patch_script.py) run the rendered
  command with stand-ins for package, service and power operations.

The checks never start Foundry or send commands to the host.
The [original offline contract](https://github.com/CraigDevJohnson/foundry/blob/7124214512f17f3df002a7fa89343dbaf353e60e/docs/host-contract.md)
describes the earlier design retired in [#73](https://github.com/CraigDevJohnson/foundry/issues/73).
