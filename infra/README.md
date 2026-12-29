# Foundry infrastructure

The OpenTofu root for Foundry's AWS resources, as set out in aws-setup's
[aws-design §6.2](https://github.com/CraigDevJohnson/aws-setup/blob/main/aws-design.md#62-foundry-game-server-repo-foundry)
and §10. OpenTofu 1.12.x, AWS provider 6.x. The Deploy workflow applies it
after Craig approves the run ([Deploying](#deploying), [ADR 0007](../docs/adr/0007-deploy-from-github-actions.md)).
Day-to-day operation of the host (DNS, certificate renewal, snapshots,
restores and the license) is in [docs/operations.md](../docs/operations.md).

| File | Holds |
|---|---|
| `backend.tf` | State in `foundry-tofu-state-793680745829` (workloads, us-west-2), key `foundry/terraform.tfstate`, native S3 lockfile, profile `var.aws_profile` |
| `providers.tf` | The workloads provider (`var.aws_profile`, 793680745829), tagging `project=foundry` and ignoring the controller's tags (`foundry:stop-command`, `foundry:stop-requested`, `foundry:stop-by`, `foundry:idle-since`) and the host's (`foundry:users`, `foundry:world`) |
| `state.tf` | The state bucket, imported after it is created by CLI, with `prevent_destroy` and a TLS-only bucket policy |
| `bootstrap/party.tf` | [Party storage](#party-storage) for the host and both controllers. The deploy role has no direct access to this bucket. |
| `network.tf` | Default VPC, its default subnet in AZ ID `usw2-az2` (us-west-2a in workloads), and the `foundry` security group: 80/tcp and 443/tcp from `0.0.0.0/0` (nginx, [ADR 0008](../docs/adr/0008-serve-foundry-on-443-through-nginx-on-the-host.md)), all IPv4 egress, no SSH and no 30000 |
| `host.tf` | The workloads host: `foundry-host` role (SSM default instance policy, `ssm:GetParameter*` on `parameter/foundry` and `parameter/foundry/*` only, `ec2:CreateTags` for [its own user count and open world](../docs/operations.md#connected-users), [write access to current parties](#party-storage), no KMS, exclusive lists for both managed and inline policies) and instance profile, the t4g.small instance (IMDSv2, no key pair, encrypted 10 GiB gp3 root), the 20 GiB `foundry-data` volume with `prevent_destroy`, the Elastic IP with `prevent_destroy`, and [alarms](../docs/operations.md#alerts) for failed status checks (D18) and a long-running host |
| `backups.tf` | To preserve a recovery point from before the last session through long breaks, the policy uses `foundry-dlm` to keep 7 daily snapshots (10:00 UTC), 4 weekly (Sunday at 11:00 UTC) and 6 monthly (first of the month at 12:00 UTC) per volume tagged `project=foundry`. The [`foundry-snapshots-missing` alarm](../docs/operations.md#alerts) counts completions across all schedules. |
| `ci.tf` | Sets the inline policy of `foundry-host-control-ci`. The role can inspect and back up this host, start and stop it, and send four parameterless SSM commands to it. These are `foundry-shutdown`, `foundry-proxy-setup`, [`foundry-diagnose`](../docs/operations.md#diagnose-the-host) and [`foundry-patch`](../docs/operations.md#patch-amazon-linux). A `removed` block hands the role to `bootstrap/` without deleting it |
| `controller.tf` | The controller The Lobby's Foundry Tool calls ([ADR 0005](../docs/adr/0005-the-lobby-calls-the-controller-through-a-function-url.md), [ADR 0006](../docs/adr/0006-the-lobby-starts-and-stops-the-host.md)), once per site environment: the `foundry-<env>-controller` Lambda (Go, provided.al2023, arm64) with its log group (30 days), the inline policy of its role, which `bootstrap/` makes inside `foundry-workload-boundary` (own log streams; `ec2:DescribeInstances`, `ssm:DescribeInstanceInformation` and `ssm:GetCommandInvocation`; `ec2:StartInstances` on the host; `ssm:SendCommand` of `foundry-stop` to the host; `ec2:CreateTags` on the host for the three stop tags and the idle timer only, [party reads and portrait caching](#party-storage); exclusive lists for both managed and inline policies), an `AWS_IAM` Function URL granted only to `site-<env>-server`, and [alarms](../docs/operations.md#alerts) for Lambda errors and failed start or stop operations. Shared by both: the parameterless `foundry-stop` document (`templates/foundry-stop.sh.tftpl`: it runs `templates/foundry-shutdown.sh` from a file of its own, then `templates/foundry-power-off.sh` only if the shutdown exits 0) and the `foundry-stop-failed` EventBridge rule, which sends a failed, timed-out or cancelled stop to the same topic. The prod function also runs the [idle check](../docs/operations.md#idle-stop): the `foundry-idle-stop` rule, its target, its invoke permission and the `foundry-idle-check-failed` alarm. A `removed` block forgets the controllers' roles without deleting them, for `bootstrap/` to adopt, if an earlier apply of this root made them |
| `templates/` | The shutdown script, the read-only report (`foundry_diagnose.py`) and first-boot user data (no secrets, never formats a disk). The gzip-compressed first-boot script installs the reverse proxy, its options helper, the certbot deploy hook, and the user sampler (`foundry-users.py`). The `foundry-proxy-setup` document carries the same files to a built host |
| `outputs.tf` | Instance, Elastic IP, root volume, data volume, Availability Zone and security group IDs for the runbook, and the controller's URLs and function ARNs per site environment for the-lobby |
| `variables.tf` | `ami_id` (AL2023 arm64; the instance ignores later changes). Change it only by committing a new default, never with `-var`, so every plan sees the same value. `controller_package_path`, the controller's zip, relative to `infra/` (default `../dist/bootstrap.zip`, which `task build` writes). `aws_profile`, the named profile for the backend and provider (default `workloads-admin`) |
| `deploy.tfvars` | The Deploy workflow's inputs: `aws_profile = null`, so OpenTofu uses the deploy role's credentials from the environment |
| `bootstrap/` | Its own root, applied by Craig: the `foundry-deployer` role the Deploy workflow runs as, the `foundry-workload-boundary` permissions boundary, and the roles inside it whose inline policies this root sets: the controllers' execution roles `foundry-dev-controller` and `foundry-prod-controller`, and the Host control workflow's `foundry-host-control-ci`, with their trust policies ([The deploy role](#the-deploy-role)). State key `foundry/bootstrap/terraform.tfstate` in the same bucket |

## Commands

The CI and Deploy workflows install the CLI pinned in [.opentofu-version](../.opentofu-version).
For a local checkout, put [tenv](https://github.com/tofuutils/tenv)'s `tofu`
proxy on your shell's PATH and run `tenv tofu install` from the repository
root. Run `tofu version` there to confirm the selected version. A standalone
CLI at the same version also works.

CI runs these checks without AWS credentials. The plan tests in `tests/`
and `bootstrap/tests/` mock the AWS provider. `tests/fixtures/bootstrap.zip`
stands in for the controller's zip.

The [policy size test](bootstrap/tests/size.tftest.hcl) uses the AWS
provider to render policy JSON locally with dummy credentials. It overrides
every AWS lookup and resource. If you add a lookup or resource to
`bootstrap/`, add its override to the test too.

```sh
tofu fmt -check -recursive infra
tofu -chdir=infra init -backend=false -input=false -lockfile=readonly
tofu -chdir=infra validate
tofu -chdir=infra test
tofu -chdir=infra/bootstrap init -backend=false -input=false -lockfile=readonly
tofu -chdir=infra/bootstrap validate
tofu -chdir=infra/bootstrap test
```

Where this file runs `aws` or `tofu` from a computer, a cloud thread counts
too; [AGENTS.md](../AGENTS.md) says what one is and how it signs in. The
tools and profiles are the same there, so the same commands and approvals
apply, including to what Craig applies with `workloads-admin`. It has no
interactive Session Manager shell; [operations](../docs/operations.md) says
what that leaves. Starting and approving a Deploy run stay Craig's, on a
phone or any browser.

A plan from a computer, to look before a Deploy run, needs an Identity Center
session (`aws sso login --sso-session identity-center`) because the backend
and providers default to the admin profile. It also needs the controller's
zip, so run `task build` first:

```sh
tofu -chdir=infra init -lockfile=readonly
tofu -chdir=infra plan
```

Always initialise this root with `-lockfile=readonly`, as
`scripts/deploy.sh` does. The deploy role can write this root's state, and a
plain `init` installs any provider the state names, which `plan` then runs
with your admin sign-in. With `-lockfile=readonly`, `init` installs only the
providers in `.terraform.lock.hcl`. If it stops with "Provider dependency
changes detected" and the commit changed no provider, treat the state as
tampered with: read its earlier versions in the bucket with the read-only
profile, and never run `init` without the flag to get past it.

Changes to `infra` are applied by the Deploy workflow, not from a computer.
The committed `.claude/settings.json` asks before any apply, import, state,
destroy or force-unlock command, and before any command that names an admin
profile.

## Deploying

Run **Actions › Deploy › Run workflow** on `main`:

1. Choose mode `plan` and run it. Approve the run when GitHub asks (the
   `deploy` environment's review). Read the plan in the run's summary: the
   resources it changes and the totals, then its digest, which also covers
   the commit the plan was made from.
2. Run Deploy again with mode `apply` and that digest as `plan`, and approve
   it. It plans again and applies only if the plan, and the commit it was
   made from, are the ones you read; if `main` or the state changed since,
   it applies nothing and posts the new plan and digest.

The summary shows which resources change and how, but not their values,
because the repository's logs are public. To read the values, run the same
plan on your computer from the same commit of `main`: `task build`, then
`AWS_PROFILE=workloads-admin scripts/deploy.sh plan`. Outside GitHub Actions
it also prints the full plan, and it changes nothing.

**Rebuild host** replaces the host's instance (see [Rebuilding the host](#rebuilding-the-host)).
Check it on both runs: the digest covers it.

## The deploy role

`bootstrap/` holds the [party bucket](#party-storage), the `foundry-deployer` role, the
`foundry-workload-boundary` boundary, and the three roles inside that
boundary: the two controllers' roles and `foundry-host-control-ci`. It is
applied by Craig with `workloads-admin`, once before the first Deploy run and
again for each change to it. So are changes to the host's role
(`foundry-host`), the snapshot policy and its role (`foundry-dlm`) and the
state bucket's settings, which the deploy role can't make: a Deploy apply
that changes one stops with `AccessDenied` at that resource.

The deploy role never makes a role or changes who may assume one. IAM has no
condition key on a trust policy, so a deploy role that could would be able
to leave behind a role an outside account assumes. It only sets the three
roles' inline policies, and only while they carry the boundary. The role can still have the host do anything
the host's role allows, by rebuilding it, setting its user data or changing
the stop document it runs, so what limits it there is that only a run you
approve, of a plan you read, holds it (ADR 0007).

In EC2 the role may make only the calls the infra root's resources make
today, reads included (`ec2_read_actions`, `ec2_create_actions` and
`ec2_change_actions` in `bootstrap/deployer.tf`), and reads user data only
from Foundry's own instances. A change that adds a new kind of EC2 resource,
or an argument that needs another call, adds that call there and is applied
to the bootstrap first.

The [policy size test](bootstrap/tests/size.tftest.hcl) targets only the two
policies under test. This keeps the protected party bucket out of the
test's simulated destroy. OpenTofu warns about targeting during that test.
The separate mocked plans check the bucket controls.

The size test excludes whitespace when counting characters. CI fails if
the deploy role's single inline policy exceeds 9,900 characters. That
leaves 340 characters below
[IAM's limit of 10,240](https://docs.aws.amazon.com/IAM/latest/UserGuide/reference_iam-quotas.html#reference_iam-quotas-entity-length).
If the policy grows too large, trim it or move statements into a managed
policy. The permissions boundary has a separate limit of 6,144 characters.

One time, in GitHub, at Settings › Environments, after the repository is
public:

1. **New environment** named `deploy`.
2. Under **Deployment protection rules**, tick **Required reviewers**, add
   yourself and click **Save protection rules**. Leave **Prevent
   self-review** unticked: you start every run yourself.
3. Under **Deployment branches and tags**, choose **Selected branches and
   tags** and add the rule `main`.

Then, on a computer with an Identity Center session, from the repository root:

```sh
tofu -chdir=infra/bootstrap init -lockfile=readonly
tofu -chdir=infra/bootstrap plan -out=bootstrap.tfplan
```

A new bootstrap creates the [party bucket](#party-storage) and its controls.
The role setup adds the boundary, the
deploy role, its inline policy, its two exclusive lists and the two
controllers' roles. It imports `foundry-host-control-ci`, which the infra root
made first, and changes it in place to put it inside the boundary. After
Craig approves it, `tofu -chdir=infra/bootstrap apply bootstrap.tfplan` prints
the role's ARN, `arn:aws:iam::793680745829:role/foundry-deployer`, which the
workflow names. A bootstrap applied before the roles moved here plans 1 to
import, 2 to add and 2 to change: the same import, the controllers' roles,
and the deploy role's inline policy. The bootstrap adopts whichever of the
three roles already exist and makes the rest, so if an apply of the infra
root made the controllers' roles first, it imports them too and changes them
in place, adding the boundary if they lack it (3 to import, 0 to add and 4 to
change, over that earlier bootstrap).

The first Deploy plan after that forgets `foundry-host-control-ci` without
deleting it, since `bootstrap/` now holds it, and so the controllers' roles
if the infra root made them.

## Party storage

The [bootstrap root](bootstrap/party.tf) owns `foundry-party-<account-id>`
in the workloads account in `us-west-2`. The provider tags it
`project=foundry`. The bucket blocks public access, disables ACLs, uses
SSE-S3 by default, denies requests without TLS and has no versioning.
OpenTofu prevents destruction. The bucket is separate from state.

| Principal | Access to this bucket |
| --- | --- |
| `foundry-host` | Put and delete only under `exports/current/`. The role must carry `project=foundry`. EC2 must have issued its credentials in this account, Region and the host's VPC. No reads or listing. |
| `foundry-dev-controller` and `foundry-prod-controller` | List with a prefix under `exports/`, read objects there, and write only under `exports/small/`. Both controllers see the same worlds. Neither can delete an object. |
| Host control, the deploy role and the site roles | No direct bucket access. Each site calls only its own controller. The deploy role can change controller code and the commands that run on the host. |

The [shared boundary](bootstrap/deployer.tf) restricts all three S3 grants
to the two controller role ARNs. This keeps the grants away from Host
control even if its inline policy changes. The host's
[`ec2:SourceInstanceARN` condition](host.tf) covers a rebuilt instance.
It also covers any other instance that receives that same role in the
same VPC. Assign the role only to Foundry.

S3 keeps one current object per world. After seven days the lifecycle
rules abort incomplete uploads and expire resized portraits. The current
export, including the original images, never expires.
[ADR 0011](../docs/adr/0011-export-the-party-at-shutdown.md) describes how
the export is replaced.

### Roll out party exports

Review each plan against the intended commit. Craig approves each change
separately. A merge alone changes nothing in AWS.

1. Craig applies `infra/bootstrap` as described [above](#the-deploy-role).
   Expect the bucket, its controls and the S3 statements in the existing
   boundary. The deployer needs no new permissions.
2. Craig applies the [host role policy](host.tf) by hand with
   `workloads-admin`. Build the controller package first. Use the
   [pinned CLI](#commands) and review the saved plan in private.

   ```sh
   task build
   tofu -chdir=infra init -lockfile=readonly
   tofu -chdir=infra plan -target=aws_iam_role_policy.host -out=party-host.tfplan
   ```

   Stop if this plan changes anything beyond the intended host policy.
   After approval, apply that exact plan with
   `tofu -chdir=infra apply party-host.tfplan`. A targeted plan covers
   only this one administrative step.
3. Run a full [Deploy plan and matching apply](#deploying) with rebuild
   off. Expect both controllers to move from 256 MB to 768 MB. Also check
   the controller code, policies and Systems Manager documents. Confirm
   that the host role has no pending edit. The deployer cannot apply it.
   A host or volume replacement is outside this rollout.
4. With nobody playing or preparing, use the
   [proxy action and live check](../docs/operations.md#party-exports).
   A new Systems Manager document alone does not install the scripts on
   an existing host.

## The controller

`controller.tf` adds `foundry-dev-controller` and `foundry-prod-controller`,
which answer The Lobby's Foundry Tool (the HTTP contract is in
[status-api.md](../docs/status-api.md)). Each Function URL is granted only to
its site's role, `site-dev-server` or `site-prod-server`. EventBridge may also
invoke the prod function, for the [idle check](../docs/operations.md#idle-stop).
Both roles must already exist:
Lambda refuses a grant to a role it can't find.

OpenTofu sets both controllers to 768 MB so Lambda allocates more CPU
for [resizing portraits on first read](../docs/operations.md#portrait-timeouts).
The setting applies to every request and the prod idle check. The function
timeout stays at ten seconds.

1. The Deploy workflow builds the zip with `task build`, which writes
   `dist/bootstrap.zip`. The same source gives the same zip, so a later plan
   after an unchanged build shows no change to the functions.
2. Run a Deploy plan. A first controller deployment adds 27 controller
   resources. Each environment gets a log group, the role's inline policy,
   two exclusive lists, the function, its Function URL, two grants to the
   site role and two alarms. Both share the `foundry-stop` document and the
   `foundry-stop-failed` rule and its target. The prod function adds the
   `foundry-idle-stop` rule, its target, its invoke permission and an alarm.
   The first plan forgets
   `foundry-host-control-ci` (1 to forget) and removes the
   `host_control_role_arn` output, which `bootstrap/` now has. If an earlier
   apply of this root made the controller, the counts differ: the plan
   changes what that apply made and forgets the controllers' roles too. It
   should change nothing else. `aws_instance.host` now states
   `instance_initiated_shutdown_behavior = "stop"`, EC2's default; if the plan
   shows any change to the host, stop and look before applying.
3. Run a Deploy apply with the plan's digest.
4. Check each environment with signed requests, from a computer. AWS lets the
   admin profile call the URL on its own permissions, so it can sign them.
   This uses `workloads-admin`, so an agent runs it only as part of the
   approved change.
   The signed calls run in a subshell: exported keys take precedence over
   `AWS_PROFILE`, so left in the shell they would turn later
   `AWS_PROFILE=workloads-readonly` commands into admin calls.

   ```sh
   url=$(tofu -chdir=infra output -json controller_urls | jq -r .dev); echo "$url"
   curl -sS -o /dev/null -w '%{http_code}\n' "${url}server"
   (
     eval "$(aws configure export-credentials --profile workloads-admin --format env)"
     curl -sS -o /dev/null -w '%{http_code}\n' --aws-sigv4 "aws:amz:us-west-2:lambda" \
       --user "$AWS_ACCESS_KEY_ID:$AWS_SECRET_ACCESS_KEY" -H "x-amz-security-token: $AWS_SESSION_TOKEN" \
       "${url}healthz"
     curl -sS --aws-sigv4 "aws:amz:us-west-2:lambda" \
       --user "$AWS_ACCESS_KEY_ID:$AWS_SECRET_ACCESS_KEY" -H "x-amz-security-token: $AWS_SESSION_TOKEN" \
       "${url}server"; echo
   )
   ```

   This prints the address, `https://<id>.lambda-url.us-west-2.on.aws/`, then
   `403` (an unsigned call is refused), then `204`, then the status JSON, such
   as `{"state":"ready","join_url":"https://foundry.craigdevjohnson.com/join",...}`.
   Repeat with `.prod`. The check never starts or stops the host: those are
   tried through The Lobby, as their own change.
5. Connect the site. In the-lobby, set `foundry_backend_url` and
   `foundry_backend_function_arn` in `infra/environments/dev/dev.tfvars` to the
   `dev` values of `tofu -chdir=infra output controller_urls` and
   `controller_function_arns`, and the `prod` values in
   `infra/environments/prod/prod.tfvars`, then deploy the site as that
   repository describes.

The functions take the instance ID from `aws_instance.host`, so a rebuild plan
also updates both. While that apply runs, the page reports no server.

## Rolling out host patching

Merging a release change never runs a patch. Before the first
[manual OS patch](../docs/operations.md#patch-amazon-linux), check both
source volumes. The backup copies their tags. The tagging grant requires
tag keys and permits only `Name`, `project` and `foundry-request`. Extra
copied tags can cause a refusal. Confirm the expected `aws/ebs` encryption
key. If either volume uses a customer managed key, review its key policy
before patching. Host control has no direct KMS grant.

The offline tests check the policy documents. They cannot establish live
authorization. Review the rendered policies with
[IAM Access Analyzer](https://docs.aws.amazon.com/IAM/latest/UserGuide/access-analyzer-policy-validation.html)
before attachment. Craig applies the infrastructure in this order.

1. Apply [`infra/bootstrap`](#the-deploy-role) by hand. For this change,
   expect only an update to `foundry-workload-boundary`. Its new snapshot
   statements require the Host control role as the principal. The
   controllers, deploy role and OIDC trust need no new permissions.
2. Run Deploy in plan mode on `main`. Check for the parameterless
   `foundry-patch` document, the shared stop lock in `foundry-shutdown`,
   and an update to the Host control inline policy. Inspect the release
   and both source volume IDs. The policy
   allows regional volume and snapshot reads, `CreateSnapshots` for the
   host and its current volumes, and snapshot tagging only during that
   request. It cannot delete or share snapshots. Stop if the plan would
   replace the instance or a volume. Resolve unrelated by-hand changes
   such as a pending DLM policy update before the apply.
3. Approve the matching Deploy apply. For later release-only changes,
   update `host_os_release` in [variables.tf](variables.tf), review and
   deploy the new document, then run the patch in a maintenance window.
   The pin selects a package repository. It does not replace the AMI or
   say which packages the instance has installed.

## Manual snapshot before upgrades

Before an upgrade, end the session and wait for the host to stop.
The OS patch task takes this backup itself. For other upgrades, run it
separately.
An agent needs Craig's approval to take the manual backup.

```sh
AWS_PROFILE=workloads-admin task host:snapshot
```

The task checks both volumes on the current host and prints a
`task host:snapshot:inspect` command. Save it so you can check the
same request after an interruption. Keep both snapshots until you
verify the upgrade. See [Operations](../docs/operations.md#snapshot-before-an-upgrade)
for inspection and cleanup.

## Rebuilding the host

Stop the host first with Host control's stop, which shuts Foundry down
cleanly. The stop OpenTofu makes doesn't run Foundry's shutdown, so an apply
that would stop a host that isn't `stopped` applies nothing
(`scripts/deploy.sh`), and a plan says so. That is an apply that replaces or
removes the host, detaches its data volume, which stops the host first, or
changes a setting the AWS provider changes only on a stopped instance, which
it stops and starts again around the change: the host's type, user data, CPU
options or capacity reservation. A bigger instance type is such a change too.
Run the Deploy plan once the host is stopped, because stopping it can change
the plan's digest.

A Deploy plan with **Rebuild host** checked (`-replace=aws_instance.host`)
keeps the data volume and the Elastic IP (both have `prevent_destroy`), and
its apply needs the box checked again. The volume attaches only after the new
instance has booted, so `/foundry` isn't mounted yet, and the new root volume
has no certificate: user data's `foundry-proxy-setup` has nginx serving port
80 only (the challenge and the redirect). After user data finishes
(`cloud-init status` reports `done`):

```sh
sudo mount -a && findmnt /foundry                 # must show the data volume
sudo certbot certonly --webroot -w /var/lib/foundry-acme -d foundry.craigdevjohnson.com
sudo /usr/local/sbin/foundry-proxy-setup          # adds port 443 now that the certificate exists
sudo systemctl enable --now foundry.service
```

Don't pass `--deploy-hook` to `certonly`: certbot saves it in the renewal
config, so each renewal would run the hook twice, once from the config and
once from the hook directory. The restored `Config/options.json` already
names the proxy (`proxyPort` 443, `proxySSL` true, no `sslCert` or `sslKey`,
[operations](../docs/operations.md#the-reverse-proxy)), so Foundry needs no
change.

Then re-sign the Foundry license on the new host
([operations](../docs/operations.md#license-after-a-rebuild)), and update the
instance and root volume IDs in `docs/operations.md` and the snapshot command
above. `tofu -chdir=infra output` prints them (`host_instance_id` and
`root_volume_id`).
