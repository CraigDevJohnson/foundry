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

## Check a change offline

Run `python3 -m unittest discover -s tests -v` from the repository root.
Run as a non-root user with Bash 4 or newer so the
[shutdown tests](../tests/test_shutdown_script.py) can exercise the real
script with a synthetic process list and stand-ins for host commands.

On Linux, follow [Host contract](../.github/workflows/host.yml) with the
[pinned OpenTofu CLI](../infra/README.md#commands). The workflow reads
the `host_instance_settings` plan from the [mocked tests](../infra/tests/foundry.tftest.hcl).

- The extractor enforces EC2’s 16 KiB limit before it decompresses user data.
  `bash -n` checks the script. `systemd-analyze verify` checks the Foundry
  service, renewal timer override, and user sampler service and timer.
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
