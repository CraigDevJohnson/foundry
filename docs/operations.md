# Operating the Foundry host

How to run the Foundry host in the workloads account, where it moved on
2026-09-29. The OpenTofu root that builds it, and how to rebuild it, is in
[infra](../infra/README.md).

Reads use the `workloads-readonly` profile. For routine host checks, use
[Diagnose](#diagnose-the-host) in **Host control**. Craig approved that fixed
report without a separate admin review. Direct commands that change AWS or
run on the host (Run Command, Session Manager) still use `workloads-admin`,
and an agent runs them only with Craig's approval. The commands assume
us-west-2. For other profile defaults, add `--region us-west-2`.

A cloud thread ([AGENTS.md](../AGENTS.md)) has these profiles and the same
tools, so the `aws` and `tofu` commands here apply there too, under the same
approval rule. It has no interactive Session Manager shell. It can use
Diagnose or, for other checks, an approved Run Command. The browser steps
(the game checks and the license page) stay Craig's, on any browser.

## Host

| Item | Value |
| --- | --- |
| Instance | `i-05dfb9abbc1caac32`, t4g.small, us-west-2a, workloads account 793680745829 |
| Address | Elastic IP `52.27.248.145` (`eipalloc-03508fd8e37c5f068`) |
| Data volume | `vol-01ef214b56c69e2ad`, ext4 label `foundry-data`, mounted on `/foundry` by `/dev/disk/by-id/nvme-Amazon_Elastic_Block_Store_vol01ef214b56c69e2ad` |
| Root volume | `vol-0956156f289881032` |
| Security group | `sg-0aa47e89292e89781`: 80/tcp and 443/tcp from anywhere, no SSH, and no 30000 ([ADR 0008](adr/0008-serve-foundry-on-443-through-nginx-on-the-host.md)) |
| [Snapshot policy](#check-monthly-snapshots) | DLM `policy-0fb1290b3a1a8478c` is configured in OpenTofu for 7 daily snapshots (10:00 UTC), 4 weekly (Sunday at 11:00 UTC) and 6 monthly (first of the month at 12:00 UTC) per volume |
| Service | `foundry.service` runs `/usr/bin/node-24 /foundry/foundryvtt/main.js --dataPath=/foundry/foundrydata --port=30000` as `foundry`, with `Restart=on-failure`. `Config/options.json` launches the `blood-lords` world at start and names the proxy (`proxyPort` 443, `proxySSL` true, no `sslCert` or `sslKey`) |
| Reverse proxy | `nginx.service` answers `https://foundry.craigdevjohnson.com` on 443 and hands requests to Foundry on `127.0.0.1:30000`; port 80 serves certbot's challenge from `/var/lib/foundry-acme` and redirects the rest to HTTPS. `/usr/local/sbin/foundry-proxy-setup` writes its configuration ([The reverse proxy](#the-reverse-proxy)) |

A rebuild changes the instance and root volume IDs; `tofu -chdir=infra output`
prints the current ones (`host_instance_id` and `root_volume_id`).

There is no key pair. For service state, use [Diagnose](#diagnose-the-host).
For deeper investigation, open a shell with Session Manager (needs the Session
Manager plugin), or run commands with Run Command:

```sh
aws ssm start-session --profile workloads-admin --target i-05dfb9abbc1caac32

aws ssm send-command --profile workloads-admin \
  --instance-ids i-05dfb9abbc1caac32 --document-name AWS-RunShellScript \
  --parameters '{"commands":["systemctl is-active foundry.service"]}' \
  --query Command.CommandId --output text
aws ssm get-command-invocation --profile workloads-admin \
  --instance-id i-05dfb9abbc1caac32 --command-id <command id> \
  --query '[Status,StandardOutputContent]' --output text
```

## Start and stop

These are the Start session and End session actions in
[CONTEXT.md](../CONTEXT.md). A stop takes no backup of its own: the latest
recovery point is the last scheduled snapshot, and the next one holds the
finished session (Craig's choice, 2026-10-16, [#7](https://github.com/CraigDevJohnson/foundry/issues/7)).

In The Lobby, use `/foundry` for status and the join link. Members with
`foundry-admin` also see **Start Foundry** and **Stop Foundry** there. See
[who has access](../CONTEXT.md#operator) and
[how the controller handles these requests](#the-lobbys-controller).

The Taskfile's host tasks find the host by its `Name=foundry` and
`project=foundry` tags, so they keep working after a rebuild. Locally they use
the AWS profile in the environment:

```sh
AWS_PROFILE=workloads-readonly task host:status   # instance state and what Foundry's join page answers
AWS_PROFILE=workloads-admin task host:start       # start, then wait up to 5 minutes for Foundry
AWS_PROFILE=workloads-admin task host:stop        # shut Foundry down, then stop the instance
AWS_PROFILE=workloads-admin task host:snapshot    # snapshot both volumes of the stopped host before an upgrade
```

Check that nobody is playing or preparing before you stop the host. A stop
disconnects everyone. A host that nobody stops [stops by itself](#idle-stop)
after an hour with nobody connected.

`host:stop` runs the parameterless `foundry-shutdown` document through SSM Run
Command. The [shutdown script](../infra/templates/foundry-shutdown.sh) checks
which world is open for the [party export](#party-exports), then runs
`systemctl stop foundry.service`. It leaves processes outside the unit alone.
It checks port 30000 for listeners and scans `/proc` for possible writers
up to 90 times, waiting one second between checks. A process blocks the
stop if any of these conditions holds.

- Its working directory or executable is under `/foundry`. This catches
  relative launches such as `node main.js` in `/foundry/foundryvtt`.
- Its executable is named `foundry` or `foundryvtt`, or is inside a
  `foundryvtt` directory.
- Its command line names `foundryvtt`, `/foundry/` or `--dataPath`.

Once both checks pass, `sync -f /foundry` flushes the volume and reports
writeback errors. After a successful flush, the host can try the
[party export](#party-exports) before the task stops the instance.

The host stays on if a shutdown check fails. This includes a process the script
can't inspect or a PID reused during the scan. Read the Run Command output.
Even an idle shell in `/foundry` can block the stop. Run `cd /` in that shell.
If you started Foundry outside the unit, shut it down cleanly where you
started it. Leave the host running until you can account for every reported
process and listener. Then check nobody is playing and retry `task host:stop`.

`host:stop` does nothing if the host is stopped. It waits if the host is
stopping. If the host is starting, it waits for boot and then shuts down.

`host:start` on a running host only waits for Foundry. `foundry.service` is enabled, so Foundry starts
with the host. `host:start` and `host:status` check `/join` as the controller does: only a direct,
complete HTTP 200 of at most 64 KiB counts, and a redirect is never followed.
If the join page isn't ready within 5 minutes, `host:start` fails and leaves the
host running.

The **Host control** workflow in GitHub Actions runs the same tasks. From
the Actions tab, pick `status`, `diagnose`, `start`, `stop`, `proxy` or
[`patch`](#patch-amazon-linux). For `stop`, `proxy` and `patch`, tick
**nobody playing** only after checking that nobody is playing or preparing.
See [The reverse proxy](#the-reverse-proxy) for `proxy`.

The workflow runs in the `foundry-host` GitHub Environment and assumes
`foundry-host-control-ci` through the workloads GitHub OIDC provider.
`infra/bootstrap/roles.tf` makes the role. `infra/ci.tf` lets it inspect
instances, volumes and snapshots in Oregon, start and stop this instance,
back up its two volumes, and send four fixed commands to the host.
These are `foundry-shutdown`, `foundry-proxy-setup`, `foundry-diagnose`
and `foundry-patch`. Set up the workflow once the role is applied.

Create the `foundry-host` environment under the repository's
Settings > Environments. Set **Deployment branches** to `main` only.
The role's trust policy pins the environment, so this rule keeps other
branches from getting the role. Craig chose to allow runs without a required
reviewer on 2026-10-09. Like Deploy, Host control names its role and allowed
AWS account in the workflow.

## Party exports

The shared shutdown script publishes the [open world's party](status-api.md#party-reads)
on a clean stop through `foundry-shutdown` or `foundry-stop`. The idle
stop and the OS patch use the same script. It reads the world ID locally
before stopping the service. If the world is closed, unknown or invalid,
it leaves all exports alone.
With a valid world but no Party sheet or an empty sheet, it publishes an
empty party. An unreadable database or an ambiguous sheet fails the export.

After the service is down, no writer or listener remains and the flush has
succeeded, the exporter reads a private temporary copy. It uploads one
complete file and removes the temporary data. The export has a 30-second
budget. An export error or timeout leaves the stop's messages, exit code
and power-off unchanged. A successful stop alone tells you nothing about
publication.

### Read the outcome

In a private Session Manager shell on the host, read the last available
entries with `sudo journalctl -t foundry-party -n 10 --no-pager`.
Match the timestamp to the stop. The
[exporter](../infra/templates/foundry-party-export.py) logs only an
outcome and, on success, counts. The stop's normal output stays the same.

| Journal entry | What to check |
| --- | --- |
| `published members=N companions=N portraits=N` | The upload succeeded. Zero members clears the previous party. Portraits count original images, including companions. |
| `skipped, no world open` | Foundry reported no open world. |
| `skipped, open world unknown` | The local status read failed or gave an invalid world ID. Check the sampler after the next start. |
| `not published` | No upload began. Check free space in `/var/tmp`, the installed reader, and the [database layout](host-contract.md#party-export), especially after an upgrade. |
| `upload unconfirmed` | The CLI did not confirm the upload. Check the current export time through the site before taking action. A lost reply can mean the new export is already current. |

The last two outcomes can end with `, out of time`, `, interrupted`
or `, internal error`. Check the host's network and S3 grant for repeated
upload failures. Keep the last good export until the next clean stop
replaces it. A missing journal entry proves nothing, for example after
a reboot without persistent logs or before the proxy action installed the
exporter. Use the signed read below to check what the site can see.

The exporter removes its private folder on failure, timeout, hangup or
termination. A power loss or `SIGKILL` can prevent that cleanup. After
such an interruption check for leftover `/var/tmp/foundry-party-*`
folders in a private session. Confirm that no export is using a folder
before removing it.

Foundry has no export alarm. To check an unconfirmed upload, verify the
`project=foundry` tag on the instance role and that EC2 issued its
credentials in the expected account, Region and VPC. See the
[access table](../infra/README.md#party-storage).

### Install and check

Complete the [infrastructure steps](../infra/README.md#roll-out-party-exports)
first. Craig approves each live step, including the check of a real party.

1. Confirm nobody is playing or preparing. Run **Host control** with
   **proxy** to install the exporter on an existing host. This action
   also runs the usual [proxy checks](#the-reverse-proxy).
2. For the Owner's check, open a world, then stop it from The Lobby after
   confirming nobody is playing or preparing. Check the normal stop
   result and that EC2 reports the host stopped.
3. Read `GET /parties/{world}` through the configured site's signed
   controller client. Compare the export time with this stop to rule out
   an older success. A direct operator request cannot stand in for the
   site role. Confirm the member and companion counts privately. If
   portraits are present, check the first read of the largest one and a
   repeat read. When the host is next available, check the
   [journal entry](#read-the-outcome) for this stop.
   Record counts and yes or no only on
   [#115](https://github.com/CraigDevJohnson/foundry/issues/115).
   Keep names, IDs, pictures, raw responses and file paths out of issues
   and workflow logs.

### Portrait timeouts

The first read of each portrait after every publication has to resize
the original. A large image can exceed the site's five-second wait.
If the controller saves the JPEG, a later read can use it. If Lambda
ends the invocation at ten seconds before the save, every attempt may
time out. A [Lambda timeout counts as a function error](https://docs.aws.amazon.com/lambda/latest/dg/monitoring-metrics-types.html).
One error in five minutes can trigger `foundry-<env>-controller-failing`.

Compare the timeout with the first portrait request in a private session.
Check whether the party manifest and other portraits still work. Avoid
repeated requests for a picture that times out. Check the
original's size and dimensions privately before changing the picture or
the controller's memory setting.

### Remove a world's export

Get Craig's approval for this deletion. With no export in progress,
remove the exact current object first. That retires all of its portrait
URLs. Then remove only that world's cache prefix, including the trailing
slash. A later shutdown with that world open can publish a new party.

Run in a private Bash session. Enter the exact world folder ID when prompted.

```bash
(
  set -euo pipefail
  unset AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN
  export AWS_PROFILE=workloads-admin AWS_REGION=us-west-2
  account=$(aws sts get-caller-identity --query Account --output text)
  [[ "$account" == 793680745829 ]] || exit 1
  bucket="foundry-party-$account"
  IFS= read -rs -p 'Enter the world ID to remove  ' world
  printf '\n'
  [[ "$world" =~ ^[a-z0-9][a-z0-9-]{0,63}$ ]] || exit 1
  key="exports/current/$world"
  aws s3api delete-object --bucket "$bucket" --key "$key" >/dev/null
  aws s3 rm "s3://$bucket/exports/small/$world/" --recursive --only-show-errors
  aws s3api list-objects-v2 --bucket "$bucket" --prefix "$key" --output json |
    jq -e --arg key "$key" '[.Contents[]? | select(.Key == $key)] | length == 0'
  aws s3api list-objects-v2 --bucket "$bucket" --prefix "exports/small/$world/" --output json |
    jq -e '[.Contents[]?] | length == 0'
)
```

Both checks should print `true`. A signed request for that world should
now return `404 no_party`. If a concurrent read recreated a cached JPEG,
the missing current object still prevents the controller from serving it.
The cache lifecycle removes remaining copies after seven days.

## Diagnose the host

Before an upgrade or when Foundry won't answer, open **Actions > Host control >
Run workflow** on `main`. Choose `diagnose` and read the **Run host task** step.
For instance state alone, use `status` to avoid starting a stopped host.

- A running host stays on. Diagnose works even if Foundry is down.
- Starting a stopped host for a check costs about a cent. If Diagnose
  starts the host, it requests a safe shutdown afterwards, even on report
  failure. Wait for the run to finish before joining. Some Foundry fields
  may be unknown during startup.
- If the run fails or is cancelled, [check the host](#start-and-stop).
  A lost startup reply or an interrupted shutdown can leave it running.
- Locally, `AWS_PROFILE=workloads-admin task host:diagnose` runs the same task.
  The usual approval rule for an admin profile applies.

The log is public. The parameterless `foundry-diagnose` document reports only
fixed `key=value` fields. An unavailable reading appears as `unknown`. The
runner checks the complete report before printing it and withholds raw errors.

| Look for | What it tells you |
|---|---|
| Foundry and nginx | Service state, restart count and start time in UTC |
| Certificate renewal | Whether the timer catches up missed runs, last and next run in UTC, deploy hook link and expiry of the certificate on disk |
| Capacity | Percent used on `/` and `/foundry`, backup size in bytes, total and used memory and swap in KiB, and out-of-memory kills this boot |
| Runtime | Node major version, Foundry's `active` flag, Foundry version and game system version |
| Boot time | `boot_to_foundry_seconds` estimates when Foundry came up from host uptime minus Foundry uptime. A later restart can change this estimate. |
| Maintenance | Whether a newer Amazon Linux release is available, plus SHA-256 hashes of the installed unit, timer override, both proxy scripts and deploy hook |

The report makes no repairs. The first Deploy plan should add the document
and allow the Host control role to send it. After apply, run `diagnose` once
and check the public log for personal information.

## Alerts

The workloads `alerts` topic in us-west-2 sends the notifications below.
The alarms also report recovery. None stops the host; the
[idle stop](#idle-stop) does that.

| Notification | What to check first |
| --- | --- |
| `foundry-snapshots-missing` | Check the [snapshot policy](#host) and the latest completed snapshots for **both** volume IDs. Look for a policy error or a missing `project=foundry` tag. |
| `foundry-host-running-long` | Check the current host state and ask the GM whether anyone is playing or preparing. Only [stop the host](#start-and-stop) once nobody needs it. If nobody is connected, find out why the [idle stop](#idle-stop) didn't stop it. |
| `foundry-idle-check-failed` | Two checks in a row failed, so a forgotten host won't stop. Read the `idle_check` lines in the prod [controller log](#the-lobbys-controller) and see [Idle stop](#idle-stop). |
| `foundry-dev-controller-change-failed` or `foundry-prod-controller-change-failed` | Check the matching [controller log](#the-lobbys-controller) for the `start`, `stop` or `keep_on` outcome. For `sent_not_recorded`, check the command ID before retrying. The stop was sent even though its tags were not saved. |
| `foundry-status-check-failed` | Check the instance and system status checks in EC2. |
| `foundry-<env>-controller-failing` | Check the function log for a crash, timeout or configuration error, including a [slow portrait](#portrait-timeouts). |
| `foundry-stop-failed` | Check the [Systems Manager command output](#the-lobbys-controller). This EventBridge rule reports a stop that failed after the controller sent it, for a Member or for the [idle stop](#idle-stop). |

The snapshot alarm counts [DLM completions](https://docs.aws.amazon.com/ebs/latest/userguide/monitor-dlm-cw-metrics.html)
across all three schedules for the last complete UTC day. Fewer than two
completions or missing data trigger the alarm. Weekly or monthly snapshots
can mask a missed daily run. The count alone cannot prove that each volume
has a recovery point.

The long-running alarm counts [EC2 status samples](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/viewing_metrics_with_cloudwatch.html),
including healthy results. It needs 60 one-minute samples in each of the
last 12 complete UTC hours. A stopped host sends no samples. A partial hour
does not count, so a mid-hour start can take almost 13 hours to trigger the
alarm. Missing telemetry can delay it further. Both alarms use
[fixed clock windows](https://docs.aws.amazon.com/AmazonCloudWatch/latest/monitoring/alarm-evaluation-window.html)
so older samples cannot fill a gap.

Each controller alerts on the first [failed change](status-api.md#logs) in
five minutes. A quiet period is normal. The two controllers each have their
own alarm even though they manage the same host.

At [CloudWatch list prices](https://aws.amazon.com/cloudwatch/pricing/) in
Oregon, five of these standard alarm metrics cost about $0.50 per month
before credits or free allowances. Failed changes and failed idle checks also
incur log ingestion and custom metric charges. CloudWatch prorates each custom metric at
$0.30 per month for the hours it receives data.

## Idle stop

Every five minutes the EventBridge rule `foundry-idle-stop` has the prod
controller look at the host once. After 60 minutes with nobody connected, the
controller sends the same clean stop a Member would. [ADR 0009](adr/0009-stop-a-forgotten-host-after-an-idle-hour.md)
has the reasons, and the [status API](status-api.md#the-idle-check) every rule.

- **Counts as idle:** zero connected users, no world open, or a join page that
  answers something other than 200, as when Foundry is down while nginx
  answers. No world open comes from the host's
  [`foundry:world` tag](#connected-users), because the join page answers 200
  then.
- **Starts the hour again:** somebody who connects, a check that can't tell, or
  a new start of the host. Somebody who came and went between two checks counts
  too, from when they left. The host looks every ten seconds, so it can miss a
  shorter visit.
- **After a failed stop** the host stays on, and the next stop comes 60 minutes
  after the failed one.

**Keep it on for an hour.** If players are late or taking a break, use this
control beside the idle stop time on the Foundry status card once
[The Lobby #459](https://github.com/CraigDevJohnson/the-lobby/issues/459) ships.
The site sends [`POST /server/keep-on`](status-api.md#post-serverkeep-on).
Each press restarts the hour. There is no cap, and the 12-hour alarm still
applies ([ADR 0012](adr/0012-keep-the-host-on-for-an-hour-from-the-press.md)).

The controller accepts a request even if the deadline just passed, as long
as the host still has an idle stop to put off. If a check has already
decided to stop the host, it still sends the stop. Wait for the host to stop
before starting it again. The local listener returns `404` for this request.

To see the timer itself, read the tag.

```sh
aws ec2 describe-tags --profile workloads-readonly \
  --filters Name=resource-id,Values=i-05dfb9abbc1caac32 Name=key,Values=foundry:idle-since \
  --query 'Tags[0].Value' --output text
```

**Pause it** before work that keeps Foundry down or its world closed for close
to an hour or more while the host runs, such as a restore, a Foundry upgrade
or looking into a failed OS patch. This changes AWS, so an agent asks Craig
first:

```sh
aws events disable-rule --profile workloads-admin --name foundry-idle-stop
aws events enable-rule --profile workloads-admin --name foundry-idle-stop
```

Turn it on again when the work is done. A Deploy apply turns it on too, because
OpenTofu keeps the rule enabled. A pause leaves a running timer as it is, and
Foundry Admin still shows its time meanwhile. If somebody connected to the
world during the pause, the hour counts from when the last of them left.

If nobody connected during the pause, or the host rebooted after they left, the
timer still counts from before the pause, and the first check after it can stop
the host at once. An open world with nobody in it does not count as a visit. To
give the host a fresh hour, use **Keep it on for an hour** before you turn the
rule on again. If the control is unavailable, clear the timer by hand first.
This changes AWS too.

```sh
aws ec2 create-tags --profile workloads-admin --resources i-05dfb9abbc1caac32 \
  --tags Key=foundry:idle-since,Value=
```

**If `foundry-idle-check-failed` fires**, read the `reason` fields of the
`idle_check` lines. A join page that answers with no fresh count means the
sampler on the host doesn't work, or that no world is open and the
`foundry:world` tag doesn't say so: the host doesn't write the tag yet, or the
tag says `unknown` because Foundry's status gave `active` as neither `true` nor
`false` ([Connected users](#connected-users)). An
`access_denied` reason or a failed tag write points at the controller's role or
the permissions boundary. Until it is fixed, stop the host yourself after play.

To roll it out:

1. Check that the count works on the host and that the host writes the
   `foundry:world` tag ([Connected users](#connected-users), steps 1 to 3).
   Without the count, every check with a world open fails. Without the tag,
   every check with no world open fails, and the host never stops by itself
   then.
2. Have Craig apply [`infra/bootstrap`](../infra/README.md#the-deploy-role) by
   hand. The plan changes the `foundry-workload-boundary` policy and the deploy
   role's inline policy, and nothing else.
3. Run Deploy. The plan adds the rule, its target, the invoke permission and
   the alarm, and changes both controllers and their inline policies. It also
   updates the text of the `foundry-stop-failed` rule.
4. Test it once with nobody playing. Start the host, open the world, and leave
   with nobody connected. Foundry Admin shows a time within about five minutes,
   and the host is `stopped` within about 75.
5. Repeat it with no world open. As the administrator, return to setup, and
   read the [`foundry:world` tag](#connected-users). It must be a time and a
   colon with no ID. That form says that Foundry's status answered `active` as
   `false`, which nobody has read on this host yet. Foundry Admin then shows a
   time within about five minutes. If the tag says `unknown`, the log says
   `unreadable`, the host won't stop with no world open, and the alarm fires.
   Then read Foundry's status on the host and record only its field names and
   the types of their values, never the values
   ([#106](https://github.com/CraigDevJohnson/foundry/issues/106)).

## DNS

Cloudflare holds `foundry.craigdevjohnson.com` as an A record for
`52.27.248.145`, proxy status **DNS only**, TTL Auto. It is set by hand
(aws-setup decision D19); nothing in this repo manages it. Keep it DNS only:
players connect straight to the host's nginx on 443
([ADR 0008](adr/0008-serve-foundry-on-443-through-nginx-on-the-host.md)), and
certbot's challenge on port 80 reaches the host directly. Turning the proxy
on is a separate decision, not needed for anything here.

The Elastic IP has `prevent_destroy` and survives a rebuild, so the record
changes only if the address does. To change it:

1. Check that the new address serves Foundry. This must print `200`:
   `curl -sS -o /dev/null -w '%{http_code}\n' --resolve foundry.craigdevjohnson.com:443:<address> https://foundry.craigdevjohnson.com/join`
2. In the Cloudflare dashboard for `craigdevjohnson.com`, open DNS > Records,
   edit `foundry`, set the IPv4 address, leave the proxy status on DNS only,
   and save.
3. `dig +short foundry.craigdevjohnson.com @1.1.1.1` returns the new address.
4. On the host, `sudo certbot renew --dry-run` succeeds, which shows that the
   renewal challenge on port 80 reaches it.

## Certificate renewal

Certbot keeps the Let's Encrypt certificate in `/etc/letsencrypt` on the root
volume, and nginx serves it straight from there
(`/etc/letsencrypt/live/foundry.craigdevjohnson.com`). Certbot answers the
challenge through nginx with the webroot authenticator
(`/var/lib/foundry-acme`, served under `/.well-known/acme-challenge/` on
port 80). The certificate was renewed on 2026-10-27 and expires on
2027-01-25; the next renewal is due from about 2026-12-26.

After the Deploy run updates the `foundry-proxy-setup` document, confirm
nobody is playing. Run Host control's [`proxy` action](#the-reverse-proxy) once.
User data runs the same setup on a rebuild. Both paths enable
`foundry-cert-boot.service` for the **next boot**. A rebuilt host still needs
its [first certificate](../infra/README.md#rebuilding-the-host).

- At boot, the unit runs after `network-online.target`, `time-sync.target`
  and `nginx.service`. If the renewal configuration exists, it runs
  `certbot renew --no-random-sleep-on-renew`. Certbot requests a new
  certificate only when due, normally about 30 days before expiry.
- Foundry starts independently. If renewal fails or exceeds two minutes,
  the unit stays failed and the journal records the reason. Both nginx
  and Foundry keep running.
- Keep `certbot-renew.timer` enabled. It runs daily at 10:00 UTC with up to
  15 minutes of random delay, set in
  `/etc/systemd/system/certbot-renew.timer.d/override.conf`.
  `Persistent=true` catches up a missed run after the host starts.
  If the timer fires during the boot check, `certbot-renew.service` waits
  for that check to finish, even if it fails.
- User data runs only at first boot, and OpenTofu ignores later changes to it.
  The host above was built on 2026-09-29, before `Persistent=true` was added,
  so its override lacks the line. The certbot package's own timer unit sets
  `Persistent=true`, so `systemctl show certbot-renew.timer -p Persistent`
  printed `Persistent=yes` on 2026-10-27, and the run missed that morning was
  scheduled within 15 minutes of the start. If it ever prints `Persistent=no`,
  add `Persistent=true` under `[Timer]` in the override, then run
  `sudo systemctl daemon-reload` and `sudo systemctl restart
  certbot-renew.timer`. The restart records when the timer started; without
  that record the next boot has nothing to catch up from.
- After a renewal, the deploy hook `/usr/local/sbin/foundry-cert-deploy`,
  linked from `/etc/letsencrypt/renewal-hooks/deploy/foundry.sh`, checks the
  nginx configuration and reloads nginx (`systemctl reload nginx`), which
  picks up the renewed files without dropping a connection. Foundry is not
  restarted and holds no copy of the certificate. `foundry.sh` must be the
  only file in that hook directory.

When the join page returns an HTTPS response, the [controller's status
log](status-api.md#logs) shows the served certificate's UTC expiry in
`certificate_expires`. Once the host has been up for at least 15 minutes,
the controller warns `certificate=renewal_due` if the certificate expires
within 30 days. If you see this warning, check `certbot-renew.timer` and
the boot and renewal journals below.

After the next start, check the boot journal through Session Manager.
The timestamps show seconds since boot. Look for Certbot to start within
two minutes. After success, the oneshot returns to `inactive`, so
`systemctl status` can exit with code 3. Check the journal for the result.

```sh
systemctl is-enabled foundry-cert-boot.service
systemctl status foundry-cert-boot.service --no-pager
journalctl -u foundry-cert-boot.service -b -o short-monotonic --no-pager
```

Use [Diagnose](#diagnose-the-host) for timer persistence, last and next run,
the deploy hook and expiry on disk. For the enabled state or journal, use
Session Manager or Run Command with approval.

```sh
systemctl is-enabled certbot-renew.timer                # enabled
systemctl show certbot-renew.timer -p Persistent        # Persistent=yes
systemctl list-timers certbot-renew.timer --no-pager    # shows the next run
journalctl -u certbot-renew.service -n 20 --no-pager    # recent runs
```

```sh
aws ssm send-command --profile workloads-admin \
  --instance-ids i-05dfb9abbc1caac32 --document-name AWS-RunShellScript \
  --parameters '{"commands":["systemctl is-enabled certbot-renew.timer","systemctl show certbot-renew.timer -p Persistent","systemctl list-timers certbot-renew.timer --no-pager","journalctl -u certbot-renew.service -n 20 --no-pager"]}' \
  --query Command.CommandId --output text
```

From anywhere, check the expiry of the certificate nginx serves. The date
advances after a successful renewal and stays the same if renewal was not
due. If a due certificate did not change, check the journal and deploy hook.

```sh
openssl s_client -connect foundry.craigdevjohnson.com:443 \
  -servername foundry.craigdevjohnson.com </dev/null 2>/dev/null |
  openssl x509 -noout -enddate
```

To renew without waiting for the timer, start the timer's service on the host
while nobody is playing: `sudo systemctl start certbot-renew.service`. Certbot
renews only when the certificate is due, and the deploy hook then reloads
nginx.

[`scripts/live-checks.py`](../scripts/live-checks.py) records the one-off
checks for [#25](https://github.com/CraigDevJohnson/foundry/issues/25).
It can change the host. Its fixed expiry check passes for any certificate
that expires after 2026-11-17. To verify a new renewal, use the OpenSSL
command above to compare the expiry dates before and after renewal.

## Connected users

Check with the group before stopping Foundry, even when the count is zero.
A GM can be preparing to play while logged out. The count is only advice for
that stop. The [idle stop](#idle-stop) is the one thing that acts on it, after
60 minutes without anybody connected.

Every ten seconds, `foundry-users.timer` runs an unprivileged
[sampler](../infra/templates/foundry-users.py). It reads
`http://127.0.0.1:30000/api/status` on the host. nginx returns 404 for
that path on both public ports. Leave the raw response on the host.

The sampler writes two EC2 tags, `foundry:users` and `foundry:world`, on its own
instance. One call writes both, so they always come from the same read. A
failed write can leave the last tags in place. The controller accepts the count
and the world for at most 30 seconds.

Anyone with AWS access to the instance tags or corresponding audit records may
see the numbers and the open world's ID. Player names, the world's title and
the rest of the response are never sent.

`foundry:users` is `<Unix seconds>:<count>` for a valid active world or
`unknown` if the read fails, exceeds two seconds or 64 KiB, or lacks
a valid count. The [admin route](status-api.md#get-adminserver) reports it.

Once the sampler has seen somebody connected, it adds the last time it did, in
Unix seconds: `<Unix seconds>:<count>:<last busy>`, or `unknown:<last busy>`.
The [idle stop](#idle-stop) counts its hour from that time when it is later
than the timer. The sampler keeps
it in `/run/foundry-users`, so a reboot forgets it. If that file is missing or
damaged, the tag has no last time and the count works as before.

`foundry:world` has one of three forms
([ADR 0010](adr/0010-name-the-open-world-in-a-tag-of-its-own.md)):

| Value | Meaning |
| --- | --- |
| `<Unix seconds>:<id>` | Foundry answered, and the world with this ID is open. |
| `<Unix seconds>:` | Foundry answered, and no world is open: `active` in its status is `false`. |
| `unknown` | The read failed or exceeded the same limits, `active` is neither `true` nor `false`, or a world is open and its ID is missing or malformed. |

An ID is 1 to 64 lowercase letters, digits and hyphens, and starts with a letter
or a digit. On a ready host both [status routes](status-api.md#the-open-world)
report a fresh ID as `checks.world`. A fresh timestamp followed by an empty
ID sets `checks.no_world` on a ready host and counts as idle for the
[idle stop](#idle-stop) unless a fresh count shows somebody connected.

To enable this on an existing host, follow these steps in order.

1. Have Craig review and apply only the `aws_iam_role_policy.host` change
   by hand. The permission allows the host to set only its own
   `foundry:users` and `foundry:world` tags. Check the plan for unrelated
   changes first.
2. Run [Deploy](../infra/README.md#the-deploy-role) to update the controllers
   and the `foundry-proxy-setup` document. Keep rebuild off.
3. With nobody playing or preparing, run [Host control **proxy**](#the-reverse-proxy)
   once to install the sampler, timer and proxy rule. First boot also
   installs them on a rebuilt host.
4. Once [The Lobby #264](https://github.com/CraigDevJohnson/the-lobby/issues/264)
   uses the admin route, compare the count with a known connection in an
   open world. After logout, leave the world open and check for zero.
   Verify that the player response omits `users` in both cases.

A host whose sampler doesn't send the last time yet needs steps 2 and 3 again,
in that order. The Deploy updates the controllers. The host keeps its old
sampler until the next **proxy** run, and the new controllers read its tag as
before. The other order breaks the count: an older controller reads the longer
tag as no count. With a world open, its idle check then fails, and
`foundry-idle-check-failed` fires after two checks. To test it, wait until
Foundry Admin shows a stop time. Then connect for about 15 seconds and leave
before the next check. The time moves to an hour after you left.

A host whose sampler doesn't send the open world yet needs steps 1 to 3 again,
in that order.

- **Step 1 comes before the others.** The sampler writes both tags in one call.
  Without the new permission EC2 refuses that call, and the count stops too.
  With a world open, `foundry-idle-check-failed` then fires after two checks.
  The deploy role can't change the host's role, so a Deploy without step 1 fails
  at that change and can still update the rest.
- **Step 3 comes after step 2** because **proxy** installs the sampler that the
  last Deploy put in its document. Run earlier, it installs the old sampler
  again and does no harm.
- **Between steps 2 and 3 everything works as before.** Both world fields
  stay absent until the host writes the tag. An older controller can ignore
  the tag or report only the ID.

To check it, read the tag with a world open and again with none. Keep the output
out of shared logs:

```sh
aws ec2 describe-tags --profile workloads-readonly \
  --filters Name=resource-id,Values=i-05dfb9abbc1caac32 Name=key,Values=foundry:world \
  --query 'Tags[0].Value' --output text
```

If the count stays unknown, check `systemctl list-timers foundry-users.timer`
and `systemctl show foundry-users.service -p Result` on the host. A successful
run can publish `unknown` while the world loads. Keep the raw status and
instance tags out of shared logs.

## The reverse proxy

nginx on the host is how players reach Foundry without a port
([ADR 0008](adr/0008-serve-foundry-on-443-through-nginx-on-the-host.md)):
`https://foundry.craigdevjohnson.com` on 443 goes to Foundry on
`127.0.0.1:30000`, WebSocket upgrades included. Port 80 serves the certificate
challenge and redirects public routes to HTTPS. Both ports deny
[`/api/status`](#connected-users). The security group opens 80 and 443 only,
so port 30000 is reached from the host alone. `/usr/local/sbin/foundry-proxy-setup`
([infra/templates/foundry-proxy-setup.sh](../infra/templates/foundry-proxy-setup.sh))
writes `/etc/nginx/nginx.conf`, `/etc/nginx/conf.d/foundry-http.conf` and,
once the certificate exists, `/etc/nginx/conf.d/foundry-https.conf`; running
it again rewrites them, so change the templates in Git, not the files.
The script also enables [certificate renewal at boot](#certificate-renewal).
User data installs and runs it on a rebuild ([infra](../infra/README.md#rebuilding-the-host)).
On a built host, a change to the proxy scripts arrives through the
`foundry-proxy-setup` document (`infra/ci.tf`): Host control's `proxy`
action, or `AWS_PROFILE=workloads-admin task host:proxy`, after the Deploy
run that updates the document. It installs the deployed scripts, runs the
setup, sets Foundry's options and restarts Foundry only if they changed, so
tick **nobody playing**. A stopped host is started for it and stopped again
after.

Foundry's side is in `/foundry/foundrydata/Config/options.json` on the data
volume. Set `proxyPort` to 443 and `proxySSL` to the JSON boolean `true`.
Each of `sslCert` and `sslKey` may be absent or null. Foundry then serves
plain HTTP on 30000 and writes its invitation links without a port. Host
control writes both certificate fields as null when it repairs a proxy
setting. A rebuild restores that file with the rest of the data volume.

Check it from anywhere. The first prints `200`, the second `301` with
`location: https://foundry.craigdevjohnson.com/`, and the third must fail to
connect:

```sh
curl -sS -o /dev/null -w '%{http_code}\n' https://foundry.craigdevjohnson.com/join
curl -sS -o /dev/null -w '%{http_code} %{redirect_url}\n' http://foundry.craigdevjohnson.com/
curl -sS -o /dev/null --max-time 10 https://foundry.craigdevjohnson.com:30000/join
```

Check nginx and Foundry service state with [Diagnose](#diagnose-the-host).
On the host, `nginx -t` checks the configuration. For recent errors, use
`journalctl -u nginx -n 20 --no-pager` and `/var/log/nginx/error.log`.
When Foundry is stopped, nginx returns 502 and the controller reports
that Foundry is not responding.

### Moving the host built on 2026-09-29 to the proxy

User data runs only at first boot, so the current host gets the proxy
through the `foundry-proxy-setup` document, once, between sessions: Foundry
restarts to pick up its new options, which disconnects everyone, and from
the Deploy apply until the document has run, nobody can reach Foundry at
all. Once this change is on `main`:

1. Run the Deploy workflow, plan then apply
   ([infra](../infra/README.md#deploying)). The plan creates the
   `foundry-proxy-setup` document and lets the Host control role send it,
   replaces the 30000 ingress rule with 443, and points both controllers at
   `https://foundry.craigdevjohnson.com/join`. Craig approves both runs.
2. Run Host control with `proxy` and **nobody playing** ticked. It starts the
   host if it is stopped, sends the document (nginx, the configuration, the
   one-time `certbot reconfigure` to the webroot, Foundry's options and a
   restart, `certbot renew --dry-run`, `/join` through nginx on the host),
   then checks `/join` from GitHub, and stops the host again if it found it
   stopped. Read the run's log: the document's output is printed in full.
3. From your computer, run the three `curl` checks above (the third fails to
   connect). Then open `https://foundry.craigdevjohnson.com` in a browser,
   log in as GM, launch a world and have a player join: the game's live
   connection is the WebSocket through nginx.
4. Record the date here.

**Done 2026-10-31.** Deploy plan and apply (digest `e0cc61723e8c21a6`, commit
`6e93745`), then Host control `proxy`
([run 41216274537](https://github.com/CraigDevJohnson/foundry/actions/runs/41216274537)):
the document installed nginx, switched the renewal to the webroot, changed
`options.json` and restarted Foundry, and the dry-run renewal passed. From
outside, `/join` answers 200 over HTTPS with the Let's Encrypt certificate,
`http://` answers 301 to HTTPS, port 30000 times out, and a WebSocket upgrade
answers 101. The browser check in step 3 is still Craig's.

If the workflow can't be used, the same thing by hand, in a Session Manager
shell as root while nobody is playing (an agent runs it only as a change
Craig has approved): install `foundry-proxy-options.py`, `foundry-proxy-setup.sh`
and `foundry-cert-deploy.sh` from `main`'s `infra/templates/` in
`/usr/local/sbin/`, each at mode 0755 with the filename extension removed.
Run `foundry-proxy-setup`, then
`foundry-proxy-options repair /foundry/foundrydata/Config/options.json`.
After a successful repair command, delete `Config/foundry.pem` and
`Config/foundry.key`. Restart `foundry.service` only if the command
printed `changed`, then run `certbot renew --dry-run`.

## Check monthly snapshots

Craig [applies the policy by hand](../infra/README.md#the-deploy-role).
The Deploy role can only read it, so a Deploy apply that includes this
policy change will fail. Monthly history starts with the first successful
run after the manual apply. DLM cannot recreate earlier recovery points.
[EBS snapshots are incremental](https://docs.aws.amazon.com/ebs/latest/userguide/ebs-snapshots.html),
so the [extra storage cost](https://aws.amazon.com/ebs/pricing/) depends
on changed blocks that would otherwise expire.

After the apply, check for `monthly` with `cron(0 12 1 * ? *)`, a retention
count of 6 and tag copying enabled.

```sh
aws dlm get-lifecycle-policy --profile workloads-readonly --policy-id policy-0fb1290b3a1a8478c \
  --query 'Policy.PolicyDetails.Schedules[].[Name,CreateRule.CronExpression,RetainRule.Count,CopyTags]' --output table
```

Once the first monthly run finishes, check for a new completed snapshot for
each [host volume](#host). Compare both volume IDs and the start times.

```sh
aws ec2 describe-snapshots --profile workloads-readonly --owner-ids self \
  --filters Name=tag:aws:dlm:lifecycle-policy-id,Values=policy-0fb1290b3a1a8478c \
    Name=tag:aws:dlm:lifecycle-schedule-name,Values=monthly Name=status,Values=completed \
  --query 'sort_by(Snapshots,&StartTime)[].[VolumeId,SnapshotId,StartTime]' --output table
```

## Patch Amazon Linux

Review OS updates monthly and sooner for urgent
[Amazon Linux advisories](https://alas.aws.amazon.com/alas2023.html).
The [Diagnose report](#diagnose-the-host) can flag a newer release.
Patching is manual. It upgrades OS packages, including the kernel when
available. Foundry core, game systems and modules are separate upgrades.

1. Pick a [numbered AL2023 release](https://docs.aws.amazon.com/linux/al2023/release-notes/document-history.html)
   and review the change to `host_os_release` in [variables.tf](../infra/variables.tf)
   in a PR. Use the three-part `system-release` RPM version, omitting the
   AMI build suffix. Review the release notes for Node.js, nginx and kernel changes.
   Follow the [rollout order](../infra/README.md#rolling-out-host-patching).
   Host control runs the deployed document. It cannot accept a release number.
2. Reserve a maintenance window outside play and preparation. Keep everyone
   out of Foundry and Foundry Admin until verification finishes. Check free
   space on the root volume, [end the session](#start-and-stop) and wait for
   `stopped`. The run incurs EC2 time and storage for two manual snapshots.
   An agent needs Craig's approval for the run and its snapshots.
3. On `main`, open **Actions > Host control > Run workflow**, choose
   **patch** and confirm **nobody playing**. The local equivalent is
   `AWS_PROFILE=workloads-admin task host:patch -- --nobody-playing`.
   Run only one of these. The task takes the [two-volume backup](#snapshot-before-an-upgrade)
   itself. Save the printed inspection command and both snapshot IDs.
4. The task verifies both snapshots completed and the same host and
   volumes are still in place. It starts that host for maintenance.
   `foundry-patch` stops Foundry with the normal writer and listener
   checks before running the [pinned package upgrade](https://docs.aws.amazon.com/linux/al2023/ug/deterministic-upgrades-usage.html).
   Compare `release_after` with the reviewed release. The report also
   shows `release_before` and `packages_changed`, the number of distinct
   RPM names added, updated or removed. A successful run schedules
   power-off and waits for EC2 to report `stopped`.
5. Start the host to boot the updated kernel and packages. From the
   repository root, run the following checks.

   ```sh
   AWS_PROFILE=workloads-admin task host:start
   curl --silent --show-error --output /dev/null --write-out '%{http_code}\n' https://foundry.craigdevjohnson.com/join
   ```

   Expect HTTP 200 with a valid certificate. Check the join page and
   [Diagnose](#diagnose-the-host) for Foundry, Node.js and nginx health.
   Keep the pair until verification passes. If nobody will play now,
   end the session again. Release the snapshots separately when ready.

The [Systems Manager execution timeout](https://docs.aws.amazon.com/systems-manager/latest/userguide/monitor-commands.html)
is 20 minutes for shutdown, upgrade and reporting together. The workflow
allows an hour for the whole operation, including backup, boot and power-off.
If the command times out, treat the package transaction as incomplete until
you have checked its history and the installed release.

**If the run fails or is interrupted**, check the host state and the
Systems Manager command history before retrying. A lost response can
leave work in progress. Inspect the original snapshot request before
creating another. A failed clean shutdown prevents the upgrade. A failed
upgrade or release check leaves the host on for inspection. Keep players
out, check `/var/log/dnf.log` privately and never force a stop during a
package transaction. The patch and both stop commands share a lock.
If another stop wins, let it finish. A concurrent stop can report a
failure even when the first operation succeeds. Check its command ID
and the EC2 state before acting on an alert. If only the patch report
is missing, read the existing command's output by ID. A rerun takes a
fresh pair, so keep the original pair.

### Roll back a failed OS patch

Use the two completed snapshots from the **same pre-patch request**.
Verify their volume IDs with the saved inspection command. Preserve both
original volumes and any later game data. Craig must approve recovery
changes and temporary volumes separately.

1. Once package operations have ended, stop the host cleanly. If the OS
   cannot boot or Systems Manager is unavailable, have Craig assess the
   failed instance before using EC2's normal stop. Wait for `stopped`.
   Record its Availability Zone, root device name, volume mappings, tags
   and `DeleteOnTermination` settings.
2. [Restore the root volume](https://docs.aws.amazon.com/ebs/latest/userguide/ebs-restoring-volume.html)
   from the root snapshot as an encrypted gp3 volume in that same zone.
   Tag it `Name=foundry-root` and `project=foundry`. Wait for it to become
   available. Detach the failed root, retain it, and attach the restored
   volume at the recorded **root device name**. Verify the attachment and
   [restore the original deletion setting](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/preserving-volumes-on-termination.html).
3. Keep the original data volume at `/dev/sdf`. The restored OS mounts it
   by volume ID. Boot the restored host with access to play still closed.
   If game files also need recovery, use the matching data snapshot and
   [restore the files](#restore-from-a-snapshot) onto that volume with
   Foundry stopped. A replacement data volume would have a different
   ID and would require reconciling both fstab and OpenTofu.
4. Repeat the join and health checks. Review the next infrastructure plan
   for the new root ID, its tags and the Host control policy's volume ARN.
   Resolve any unexpected replacement before applying. Keep the failed
   root and backup pair until Craig confirms recovery.

## Snapshot before an upgrade

Take a manual backup of both volumes before a Foundry or host upgrade.
When nobody is playing, [end the session](#start-and-stop) and wait for
the host to stop. An agent needs Craig's approval for this backup.

```sh
AWS_PROFILE=workloads-admin task host:snapshot
```

The task finds the current host by its tags. It refuses a running host
or an unexpected layout. It checks the root volume and the data volume
at `/dev/sdf` against [the host configuration](../infra/host.tf).

Before asking EC2 for a snapshot pair, the task prints a read-only
command. Save it. Each snapshot copies the source volume's tags and
carries the description `foundry pre-upgrade`. The two snapshots share
a unique `foundry-request` tag. The task sends the request once and
reports success only after both snapshots have completed.

If you lose the reply or interrupt the wait, run the printed command
with the read-only profile. It works after a rebuild, too. Substitute
the original volume IDs and request ID.

```sh
AWS_PROFILE=workloads-readonly task host:snapshot:inspect -- --root ROOT_VOLUME --data DATA_VOLUME --request REQUEST_ID
```

If a snapshot is missing or pending, check again. A missing result
does not prove the request failed. Confirm both snapshots are ready
before upgrading. Never use a failed or partial pair for recovery.

DLM leaves manual backups in place. After verifying the upgrade,
identify the two snapshot IDs before you release them separately.

```sh
aws ec2 describe-snapshots --profile workloads-readonly --owner-ids self \
  --filters '[{"Name":"description","Values":["foundry pre-upgrade"]}]' \
  --query 'Snapshots[].[SnapshotId,VolumeId,StartTime,State]' --output table
aws ec2 delete-snapshot --profile workloads-admin --snapshot-id <snapshot id>
```

## Restore from a snapshot

Restore by copying files back from a volume made from a snapshot. That volume
has the same ext4 label and UUID as the live data volume, so mount it only by
its own device link, read-only. `/foundry` is mounted by volume ID, so the copy
can't take its place.

1. Pick the newest completed snapshot of the data volume that predates the
   damage. If the last session damaged a world, compare `StartTime` with the
   start of that session. After a long break, only a monthly snapshot may
   be old enough. A monthly snapshot survives five later monthly runs,
   so the recovery window is about five months.

   ```sh
   aws ec2 describe-snapshots --profile workloads-readonly --owner-ids self \
     --filters Name=volume-id,Values=vol-01ef214b56c69e2ad Name=status,Values=completed \
     --query 'sort_by(Snapshots,&StartTime)[].[SnapshotId,StartTime,Description]' \
     --output table
   ```

2. Create a volume from it in the host's Availability Zone, and attach it:

   ```sh
   aws ec2 create-volume --profile workloads-admin --snapshot-id <snapshot id> \
     --availability-zone us-west-2a --volume-type gp3 \
     --tag-specifications 'ResourceType=volume,Tags=[{Key=project,Value=foundry},{Key=purpose,Value=restore}]' \
     --query VolumeId --output text
   aws ec2 wait volume-available --profile workloads-admin --volume-ids <volume id>
   aws ec2 attach-volume --profile workloads-admin --volume-id <volume id> \
     --instance-id i-05dfb9abbc1caac32 --device /dev/sdg
   ```

3. On the host, mount it read-only by its device link. The link ends in the
   volume ID without the dash. `noload` skips the journal replay, which would
   otherwise write to the volume.

   ```sh
   RESTORE_DEV=/dev/disk/by-id/nvme-Amazon_Elastic_Block_Store_<volume id without the dash>
   lsblk -o NAME,SIZE,FSTYPE,LABEL,SERIAL "$RESTORE_DEV"
   sudo mkdir -p /mnt/restore
   sudo mount -o ro,noload "$RESTORE_DEV" /mnt/restore
   sudo ls /mnt/restore/foundrydata/Data/worlds /mnt/restore/foundrydata/Config
   ```

4. Copy back what you need while Foundry is stopped. For one world, move the
   current copy out of `Data/worlds` first, so Foundry doesn't see two:

   ```sh
   sudo systemctl stop foundry.service
   sudo mv /foundry/foundrydata/Data/worlds/<world> /foundry/<world>.before-restore
   sudo cp -a /mnt/restore/foundrydata/Data/worlds/<world> /foundry/foundrydata/Data/worlds/
   sudo systemctl start foundry.service
   ```

   Check the world as GM, then delete `/foundry/<world>.before-restore`.

5. Clean up. Unmount, detach and delete the restore volume:

   ```sh
   sudo umount /mnt/restore
   aws ec2 detach-volume --profile workloads-admin --volume-id <volume id>
   aws ec2 wait volume-available --profile workloads-admin --volume-ids <volume id>
   aws ec2 delete-volume --profile workloads-admin --volume-id <volume id>
   ```

   The restore volume carries `project=foundry` (aws-design G10), so DLM can
   snapshot it during any run. Runs start within an hour of 10:00 UTC daily,
   11:00 UTC on Sundays and 12:00 UTC on the first of each month. DLM stops
   managing those snapshots once you delete the volume, so delete them by
   hand. The filter below matches only snapshots of the restore volume.

   ```sh
   aws ec2 describe-snapshots --profile workloads-readonly --owner-ids self \
     --filters Name=volume-id,Values=<volume id> \
     --query 'Snapshots[].[SnapshotId,StartTime,State]' --output table
   aws ec2 delete-snapshot --profile workloads-admin --snapshot-id <snapshot id>
   ```

Replacing the whole data volume is an OpenTofu change, because the volume has
`prevent_destroy`; plan it separately.

## License after a rebuild

`Config/license.json` holds the license key and a signature bound to the
machine. After a move or a rebuild the key stays, but the signature no longer
matches, so Foundry shows its license page until the license is signed again:

1. Open `https://foundry.craigdevjohnson.com/license`.
2. Accept the end-user license agreement. Foundry signs the key in
   `license.json` for the new host.

If `license.json` is lost, the key is also in workloads Parameter Store as
`/foundry/license-key` (SecureString). Craig reads it in the console and
enters it on `/license`. It never goes in Git, chat or logs.

## Move record

Foundry moved from the hand-built host in the management account to this host
in refactor Phases 7-9 ([aws-setup #30](https://github.com/CraigDevJohnson/aws-setup/issues/30);
its plan, `docs/refactor-plan.md`, is in that repo's history).

- **2026-09-29, cutover.** `/foundry` and `/etc/letsencrypt` were copied from
  the old host through the temporary `foundry-migration-793680745829` bucket,
  because snapshots under the default `aws/ebs` key can't be shared across
  accounts. At cutover `foundrydata/Data` held 35,756 files. The world folders
  from the "Before Migration v14" snapshot were restored under
  `foundrydata/Backups/pre-v14` (decision D21). Craig accepted the license
  agreement on `/license`, which re-signed the license for the new host.
- **2026-09-29 11:12 UTC, DNS switch.** The Cloudflare `foundry` record changed
  from a CNAME to the old host's EC2 name (Elastic IP 52.42.5.45) to the
  DNS-only A record for `52.27.248.145`. `certbot renew --dry-run` then
  succeeded on the new host.
- **2026-09-29 20:54 UTC, old host stopped.** `i-01b0381fb22db508f` in
  management (180294223248).
- **2026-09-29, Phase 9.** A restore test from a post-migration snapshot of the
  data volume passed. The world folders and user files of the old "pre-character
  updates" snapshot were copied to `foundrydata/Backups/pre-character-updates`.
  The old host, its hand-built resources and all 8 management snapshots were
  deleted, and foundry #18 removed the interim OpenTofu resources
  (`mgmt_interim.tf`) and the transfer bucket (`migration.tf`)
  ([aws-setup #30](https://github.com/CraigDevJohnson/aws-setup/issues/30)).

New host at the move: instance `i-05dfb9abbc1caac32` (t4g.small, us-west-2a),
Elastic IP `52.27.248.145` (`eipalloc-03508fd8e37c5f068`), data volume
`vol-01ef214b56c69e2ad`, root volume `vol-0956156f289881032`, security group
`sg-0aa47e89292e89781`, DLM policy `policy-0fb1290b3a1a8478c`.

## The Lobby's controller

The Lobby's Foundry Tool reads the host's state from the controller,
`foundry-dev-controller` and `foundry-prod-controller`, one per site
environment (`infra/controller.tf`; deploying it is in
[infra](../infra/README.md#the-controller)): EC2's state, the SSM
agent's connectivity, whether `/join` answers and whether a stop is under way.

The Lobby checks [Member access](../CONTEXT.md#operator) before it calls
the [status API](status-api.md). Only Foundry Admin offers the start and
stop actions described in [ADR 0006](adr/0006-the-lobby-starts-and-stops-the-host.md).

A start asks EC2 to start the instance. Once the Member confirms nobody
is playing, a stop sends the `foundry-stop` document. It runs the same
shutdown as `host:stop`. If shutdown fails, the host stays on. If it
succeeds, the document schedules power-off one minute later. EC2 stops
the instance because its instance-initiated shutdown behavior is `stop`.

A failed, timed-out or cancelled `foundry-stop` emails through the workloads
`alerts` topic (the `foundry-stop-failed` EventBridge rule). Foundry may then be
down while the host runs. Read the command's output and
[resolve the cause](#start-and-stop). Then retry with `task host:stop` or
the Host control workflow, or start Foundry again. The alert names the
command (`command-id`), and the host's `foundry:stop-command`
tag holds the latest one. Reading command output uses `workloads-admin`, so an
agent asks Craig first:

```sh
aws ec2 describe-instances --instance-ids i-05dfb9abbc1caac32 \
  --query 'Reservations[0].Instances[0].Tags[?starts_with(Key, `foundry:stop`)]' \
  --output table --profile workloads-admin
aws ssm get-command-invocation --command-id <id> --instance-id i-05dfb9abbc1caac32 --profile workloads-admin
```

The function logs each change as `start`, `stop` or `keep_on`. The line says
[who asked](status-api.md#who-asked), including the Member when the site's
role signed the request. The [idle stop](#idle-stop) uses the caller `idle-stop`.

The `foundry-<env>-controller-failing` alarm emails through the workloads
`alerts` topic when the function crashed, timed out, or could not start, for
example with an invalid `FOUNDRY_*` setting. The page then can't show the
status. The function's lines are in `/aws/lambda/foundry-<env>-controller`
(kept 30 days). Reading them uses `workloads-admin`, so an agent asks Craig
first:

```sh
aws logs tail /aws/lambda/foundry-prod-controller --profile workloads-admin --since 1h
```

A rebuild changes the instance ID the functions watch. The rebuild's Deploy
plan updates them, so apply it in full.

### The last run

The controller writes three tags on the host in one `CreateTags` call for each
stop it sends.

| Tag | Value |
| --- | --- |
| `foundry:stop-command` | The Systems Manager command ID |
| `foundry:stop-requested` | The time of the stop request in UTC |
| `foundry:stop-by` | `idle` for the [idle check](#idle-stop), `lobby` for the site's role, or empty for any other caller |

While the host is stopped, [admin status](status-api.md#get-adminserver) uses
EC2's launch time and the last two tags for `last_run`. Host control runs
`task host:stop`. That task and a stop in the EC2 console leave the tags alone.
A request from this run still appears even if its shutdown failed.

Merging the pull request changes nothing in AWS. Craig performs the following
steps. **Apply bootstrap before Deploy.** Otherwise EC2 refuses the three-tag
write. The host still gets the command, but the controller can't follow it
and logs `sent_not_recorded`.

1. Apply [`infra/bootstrap`](../infra/README.md#the-deploy-role) by hand. The
   plan must add `foundry:stop-by` to `foundry-workload-boundary`. Check the
   deploy role's inline policy if it appears in the plan. It refers to the
   boundary by ARN and needs no new permission. Stop for any other changes.
2. Start and approve [Deploy](../infra/README.md#the-controller). Check that
   the plan updates both controllers and their inline policies.
3. With nobody playing or preparing, start the host and stop it from The Lobby.
   Once EC2 reports `stopped`, set `INSTANCE_ID` to the current Foundry host ID
   and read the three tags. Keep the output private.

```sh
aws ec2 describe-tags --profile workloads-readonly --region us-west-2 \
  --filters "Name=resource-id,Values=${INSTANCE_ID:?Set INSTANCE_ID to the Foundry host ID}" \
    Name=key,Values=foundry:stop-command,foundry:stop-requested,foundry:stop-by \
  --query 'Tags[].[Key,Value]' --output text
```

Check that the command ID is present, the request time matches this stop and
`foundry:stop-by` is `lobby`.
