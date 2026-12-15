# What runs on the Foundry host

[OpenTofu](../infra/host.tf) reads the [service template](../host/templates/foundry.service),
removes the old preflight command, selects `/usr/bin/node-24` and sets
`Restart=on-failure` with a five-second delay. The unit installed on the
host includes those changes.

[First boot](../infra/templates/user-data.sh) installs the unit and the
override for `certbot-renew.timer`. See [certificate renewal](operations.md#certificate-renewal)
for the boot check, daily schedule and nginx reload.

[Host control](../Taskfile.yml) runs `foundry-shutdown` before stopping the
instance. [The controller](../infra/controller.tf) sends `foundry-stop`,
which embeds the same [shutdown script](../infra/templates/foundry-shutdown.sh)
and schedules power-off only after it succeeds. Both paths leave the host
running if a writer remains. See [Start and stop](operations.md#start-and-stop)
for how to handle a blocked stop.

## Check a change offline

Run `python3 -m unittest discover -s tests -v` from the repository root.
Run as a non-root user with Bash 4 or newer so the
[shutdown tests](../tests/test_shutdown_script.py) can exercise the real
script with a synthetic process list and stand-ins for host commands.

On Linux, follow [Host contract](../.github/workflows/host.yml) with the
[pinned OpenTofu CLI](../infra/README.md#commands). The workflow reads
the `host_instance_settings` plan from the [mocked tests](../infra/tests/foundry.tftest.hcl).

- `bash -n` checks EC2 user data. `systemd-analyze verify` checks the
  service and the renewal timer override extracted from that script.
- The stop and proxy commands from Systems Manager and the three shell
  scripts embedded in them must pass both `bash -n` and ShellCheck.

The checks never start services or send commands to the host.
The [original offline contract](https://github.com/CraigDevJohnson/foundry/blob/7124214512f17f3df002a7fa89343dbaf353e60e/docs/host-contract.md)
describes the earlier design retired in [#73](https://github.com/CraigDevJohnson/foundry/issues/73).
