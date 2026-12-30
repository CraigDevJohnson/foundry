---
name: verify-foundry
description: "Prove changes to Foundry's controller on the local port and a stand-in Lambda runtime. Exercise status, start, stop, keep-on, the party exports and the scheduled idle check against local stand-ins for EC2, Systems Manager, S3 and the join page. Use after changing cmd/lambda or internal/, or to verify the controller offline. Keep evidence in .verify/. No AWS credentials needed."
---

# Verify Foundry

Build the controller from this checkout and drive it through its entry points. A local port serves the same routes as `task run`. A stand-in Lambda runtime takes Function URL events like the ones The Lobby sends, and the event that runs the idle check. See the [status API](../../../docs/status-api.md) for the contract.

Nothing here uses AWS credentials or reaches AWS, GitHub, The Lobby or the real host. `task run` does, with your own credentials. Do not use `task run` to verify, and never send a request to `http://127.0.0.1:8083`, where it listens.

## Launch

Run every command from the repository root.

```sh
.agents/skills/verify-foundry/scripts/control-foundry launch
```

The rest of this skill writes that path as `control-foundry`. Write the path out each time, or put the folder on `PATH` if your shell keeps state between commands:

```sh
export PATH="$PWD/.agents/skills/verify-foundry/scripts:$PATH"
```

Launch needs what the repo already needs: Go (`go.mod` names the version), Python 3.9 or newer, `git` and `openssl` on `PATH`. It also needs `ps` (on Linux, `/proc`), to tell its own processes from others: a sandbox that refuses `ps` stops launch before it makes anything. It installs no tool. The first build may download the Go modules that `go.sum` pins into Go's module cache, as any build of this repo does. Launch does this:

1. Builds `./cmd/lambda` for this computer with the build tag, `-trimpath` and `-buildvcs=false` of `task build`. It leaves out what makes the Lambda artifact: the Linux ARM64 target, `CGO_ENABLED=0` and `-ldflags='-s -w'`.
2. Makes a certificate for this run with `openssl`.
3. Starts the stand-ins (`scripts/standin.py`) on loopback ports the operating system picks: one endpoint for EC2, Systems Manager and S3, Foundry's join page over HTTPS, and the Lambda Runtime API. It also builds `scripts/portrait_colors.go`, which decodes a portrait for `--expect-portrait`.
4. Starts the controller on a free local port (`FOUNDRY_ADDR`), and starts it again on the stand-in Lambda runtime with `FOUNDRY_SITE_ROLE_ARN` set, as the deployed function has it.
5. Checks that the run is usable, not just up: with the stand-in host running and its join page answering, both controllers must answer `GET /server` with `"state":"ready"`. Then it puts the stand-in host back to the baseline.

The run is ready when launch prints `Run <id> is live.` followed by the local port's address and the evidence folder. The first build can take a minute; later launches take a few seconds.

The baseline is a host EC2 reports `stopped`, with its Systems Manager agent online, its join page up, no stop recorded, no party export and no faults. `control-foundry world reset` returns to it.

If launch fails, it says why, stops what it started and leaves its logs in `.verify/<run id>/logs/`. `The checkout does not build` means the Go code does not compile: that is a finding about the code, not about this skill.

A run that is never cleaned up cleans itself up after 120 minutes (`--ttl-minutes`): its processes stop, its logs go to the evidence, its scratch folder is removed, and `control-foundry runs` lists it as `expired`. A run whose processes died another way, such as a restart of this computer, is listed as `stale`. Nothing can drive a stale run, no command picks it, and [Cleanup](#cleanup) says how to clear it away.

## Doctor

```sh
control-foundry doctor
```

Doctor only reads, and its reads leave the run as it was. They change nothing on the stand-in host, they do not set off a world change that waits for an AWS call (`world host --after`), and `expect` counts neither the AWS calls nor the log lines they cause. Run it first whenever anything looks off, in the middle of a recipe too. It exits 0 only when all of this holds:

- the run is live and its scratch folder exists;
- its three processes are the ones launch started, by PID and start time, and neither controller has exited;
- `control-foundry runs` lists it as live to a caller in another time zone and language;
- the controller was built from `cmd/`, `internal/`, `go.mod` and `go.sum` as they are now;
- the local port answers `GET /healthz` with 204;
- a `GET /server` reached the stand-in EC2 and agrees with what the stand-in holds;
- the controller on Lambda answers;
- the stand-in host is as it was before doctor read it;
- nothing tried to reach outside the stand-ins.

`the Go sources changed after launch` means the run still serves the build from before your edit. Clean up and launch again; there is no reload.

## Drive

Three entry points reach the controller. Where a feature offers the first two, a proof drives both.

| Entry point | Who uses it for real | Command |
| --- | --- | --- |
| Local port | An operator with curl, after `task run` | `control-foundry request METHOD PATH` |
| Lambda | The Lobby's site, through the Function URL | `control-foundry invoke METHOD PATH` |
| Schedule | EventBridge, every five minutes | `control-foundry idle-check` |

```sh
control-foundry request GET /server
control-foundry request POST /server/start
control-foundry request POST /server/stop --json '{"nobody_playing": true}'
control-foundry invoke POST /server/stop --json '{"nobody_playing": true}' --member member@example.com
control-foundry invoke GET /server --caller operator
control-foundry invoke GET /admin/server --caller site
control-foundry invoke POST /server/keep-on --member member@example.com
```

`request` sends what curl sends: no browser headers unless you add them with `--header "Name: value"`. `invoke` hands the controller a Function URL event. `--caller` is the identity AWS would have verified: `site` (the default), `other-site`, `operator`, `unsigned`, or a full session ARN. `--member` is the `X-Lobby-Member` header.

Written like that, `request` and `invoke` only show the answer. They exit 0 whatever it is: a `409` or a `503` is shown, not checked. To check the exchange, say what it must be:

```sh
control-foundry world reset
control-foundry world host pending
control-foundry request POST /server/stop --json '{"nobody_playing": true}' --label stop-refused-starting \
  --expect-status 409 --expect-code starting --expect-calls SendCommand=0 --expect-log stop:outcome=refused_starting
```

- `--expect-status`, `--expect-code`, `--expect-state`, `--expect-checks`: the answer's HTTP status, and `code`, `state` and `checks` in its JSON body.
- `--expect-seconds LOW-HIGH`: how long the answer took.
- `--expect-body TEXT`, `--expect-absent TEXT`, `--expect-header "Name: value"`: text the body must hold, text it must not hold, and a header the answer must carry.
- `--expect-calls`: how often the controller called AWS operations for this one request, such as `SendCommand=1,CreateTags=0`, or `none` for no AWS call at all. `ec2`, `ssm` and `s3` count every call to that service: `ec2=0,ssm=0`.
- `--expect-call OPERATION:KEY=VALUE,...`: an AWS call it made for this one request, with these parameters, such as `'SendCommand:DocumentName=foundry-stop,TimeoutSeconds=60'`. EC2's parameters have the names of its Query API (`ResourceId.1`, `Tag.1.Key`). A count alone does not show what was asked for.
- `--expect-log MSG:KEY=VALUE,...`: a log line the controller wrote for this one request.
- `--expect-portrait COLORS`, on `invoke` only: the body came base64-encoded and is a whole JPEG of 384 by 384, at most 100,000 bytes, with no metadata, that shows these four colors top left, top right, bottom left and bottom right.
- `--expect-idle-stop-at timer`, on `invoke` only: the answer's `idle_stop_at` is 60 minutes after the idle timer that the stand-in host holds. `--expect-idle-stop-at request` also checks that the timer holds the time of this request.

A body that is not text is shown as its size and a digest, never as bytes, and a long one is cut after 4,000 characters. The checks still read all of it.

`idle-check` has no answer to check. It takes the last three: `--expect-calls`, `--expect-call` and `--expect-log`.

With any of them, the step gets a verdict and the command exits 1 unless every one holds. Every `request`, `invoke` and `idle-check` in the recipes carries them. An expectation that would check nothing is refused with exit status 2: an empty one or an empty part of one, such as an unset variable leaves, an AWS operation or a check that does not exist, or a second value where one can hold.

The stand-in host is everything the controller can see. Set it with `control-foundry world`:

```sh
control-foundry world show
control-foundry world reset
control-foundry world host running --launched-ago 15m
control-foundry world agent offline
control-foundry world join-page down
control-foundry world stop-command Success
control-foundry world idle-since 61m
control-foundry world fault DescribeInstances UnauthorizedOperation --http 403
control-foundry world host pending --after DescribeInstances
control-foundry world party export test-1
```

- `world host`: the state EC2 reports: `stopped`, `pending`, `running`, `stopping`, `shutting-down`, `terminated` or `absent`. `--launched-ago` sets how long ago EC2 started the host; `--no-launch-time` makes EC2 give none. `--after OPERATION` makes the change right after the next call of that AWS operation that the controller makes for a `request` or an `invoke`, which stands for someone else changing the host between two of its calls.
- `world agent`: the Systems Manager agent: `online`, `offline` or `absent` (no record).
- `world join-page`: how Foundry's join page answers: `up` (200), `down` (connection reset), `bad-gateway` (502), `license` (302 to `/license`), `oversize` (more than 64 KiB), `slow` (no answer within the probe's 3 seconds) or `untrusted` (a certificate the controller does not trust).
- `world stop-command`: what Systems Manager reports for the stop the controller sent since the last `world reset`: a status such as `Pending`, `InProgress`, `Success`, `Failed`, `TimedOut` or `Cancelled`, `Unheard-of` for one the controller does not know, or `forget` for a record it no longer keeps. `--requested-ago` moves the stop into the past. `--document NAME`, `--command-id ID` and `--instance ID` make it the record of another document, another command or another instance. Before a stop was sent it answers `no stop has been sent since the last world reset`.
- `world idle-since`: moves the idle timer to this long ago, such as `61m`.
- `world tag KEY VALUE` sets a stop tag, the idle timer, the host’s count tag or its open-world tag in the stand-in. Use `foundry:stop-command not-a-command-id` for a bad stop or `foundry:users "$(date +%s):0"` for a fresh zero. A third field is the last time the host saw somebody connected: `foundry:users "$(date +%s):0:$(($(date +%s) - 300))"` for five minutes ago. `foundry:world "$(date +%s):test-world"` is an open world, `foundry:world "$(date +%s):"` is Foundry with no world open, and `foundry:world unknown` is a reading that failed.
- `world party export ID` publishes an invented party as the current export of `test-world`, or of `--world ID`, in place of the one before. `--empty` has no members. `--broken footer`, `lengths` or `portrait` is an export the controller must not trust. `world party remove` deletes it. `export`, `remove` and `spoil-copies` take `--after OPERATION:KEY=VALUE,...`: the change then follows the controller's next such call, such as `--after GetObject:Key=exports/current/test-world`.
- `world party spoil-copies` puts metadata in every small copy the controller kept. `world party missing-key 404` makes S3 answer a missing key with `404 NoSuchKey` instead of `403 AccessDenied`.
- `world fault OPERATION CODE`: one AWS operation fails with that error code until you set it to `ok`. `hang` gives no answer in time.

The stand-in changes by itself only where AWS would at once: `StartInstances` on a stopped host makes it `pending`, `SendCommand` records an `InProgress` stop, `CreateTags` writes the tags, `PutObject` keeps a small portrait. What takes time on AWS is yours to do: `world host running` is EC2 finishing the boot, `world stop-command Success` is the shutdown finishing, `world host stopping` then `world host stopped` is the host powering off. Rules about time are reached by saying how long ago something happened, never by waiting.

Check an end state with `expect`. It exits 0 only when every part holds, and 1 otherwise. This one holds after a stop was sent to a running host:

```sh
control-foundry expect --label "stop-sent after" --state stopping --checks stop=in_progress \
  --calls SendCommand=1,CreateTags=1,StopInstances=0 --world stop-command=InProgress \
  --tagged foundry:stop-command,foundry:stop-requested,foundry:stop-by --log stop:outcome=sent
```

- `--state`, `--checks`, `--status`, `--code`: what `GET /server` answers now. `--via lambda` reads through Lambda instead of the local port.
- `--calls`: how often the controllers called an AWS operation since the last `world reset`, or `none` for no AWS call at all.
- `--world`, `--tagged`: what the stand-in EC2, Systems Manager and S3 hold now. `--world idle-since=set` and `idle-since=none` say whether the idle timer runs. Check the sender with `--world stop-by=lobby` or `stop-by=idle`. Use `empty` for a cleared tag, `none` for a missing tag and `unknown` for any other value. `--world party=test-world/test-1,small-copies=1` says which export is current and how many small copies are kept.
- `--log MSG:KEY=VALUE,...`: a controller log line since the last `world reset`. `--never-logged TEXT`: text that must not be in the logs since then.

`--calls`, `--log` and `--never-logged` count what your `request`, `invoke` and `idle-check` commands caused. They leave out the reads control-foundry makes for itself: doctor's, and the `GET /server` behind `--state`, `--checks`, `--status` and `--code`. So a check can't pass on its own read.

To check a command such as curl, reset the stand-in host and use `cli` from the repository root.

```sh
control-foundry world reset
control-foundry cli --label local-curl --expect-exit 0 --expect-stdout '"state":"stopped"' 'curl -sS "$VF_URL/server"'
```

Keep the single quotes so the helper's shell fills in `$VF_URL` (the local port), `$VF_CONTROLLER` (the built controller), `$VF_SCRATCH`, `$VF_EVIDENCE`, `$VF_REPO` and `$VF_RUN`. The command gets a limited environment with stand-in AWS credentials and the stand-in proxy.

`cli` records the command, its exit status, stdout and stderr. Set `--expect-exit`, `--expect-stdout` or `--expect-stderr` to check the result. Without expectations, `cli` returns the command's exit status.

The recipes are in `features/`. Read [features/README.md](features/README.md) first, then the file for the feature you changed. `control-foundry --help` and `control-foundry COMMAND --help` list every option.

## Evidence

Evidence goes to `.verify/<run id>/` at the repository root. Git ignores that folder. Never commit it.

Every `launch`, `doctor`, `world` change, `request`, `invoke`, `idle-check`, `expect` and `cli` writes a numbered file under `.verify/<run id>/steps/` as it happens, and prints the same text. A `request` or `invoke` step holds the request, the answer, the controller's log lines for it, every AWS call the controller made and every request it sent to the join page. Put the sub-feature's ID in `--label`: it names the step's file and its row in the summary. When the driving is done:

```sh
control-foundry evidence
```

That writes `.verify/<run id>/summary.md`, one row for each step with its verdict, and copies the logs into `.verify/<run id>/logs/`: both controllers' logs, `aws-calls.jsonl` (every call they made), `join-page.jsonl`, `build.log` and `standin.log`. Cleanup does the same, so the logs are never lost.

A proof meets these standards:

- **Drive the real path.** `request`, `invoke` or `idle-check` against the running controller, or the real command through `cli`. A unit test, a call to a Go function or a file made by hand is not a proof.
- **Show the check failing first.** Run the feature's `expect` or `cli` check before the user action and see it exit 1. Then act. Then see it exit 0. Label the two steps, for example `--label "stop-sent before"` and `--label "stop-sent after"`. A check that passes before the action proves nothing.
- **Give a refusal a sign of its own.** `SendCommand=0`, `StartInstances=0` and `--never-logged` are also true when nothing was asked. A refusal is proven by the request's own `--expect-status` and by something only that request leaves, such as the `stop` log line with its outcome. An absence counts only beside those.
- **Capture the action and what it changed.** The action's step shows the answer and the AWS calls, checked by its `--expect-...` options. The `expect` step shows the status read back and what the stand-in holds afterwards (`--world`, `--tagged`, `--calls`): the answer alone is not enough.
- **Stand-ins only at real boundaries.** They replace the AWS API, the join page's address, the trust store and the Lambda Runtime API. Nothing inside the controller is replaced, and nothing in `cmd/` or `internal/` is changed for the run.
- **No AWS is observed, not assumed.** The controllers get stand-in credentials, an environment with nothing of yours in it, and the stand-in as their only proxy. A command run through `cli` gets the same credentials and proxy. An attempt to reach any other computer through that proxy is refused, shown in that step as `REFUSED`, fails that step, is written to `logs/blocked.jsonl` and fails doctor. The proxy stops what honors proxy settings: the controller, curl, Git over HTTPS and Python do. It can't stop a command that ignores them, such as `ssh`: run no such command through `cli`.

## Cleanup

```sh
control-foundry cleanup
```

Cleanup stops the run's three processes, removes its scratch folder and marks the run `cleaned`. It never kills by name: each PID is checked against the start time recorded at launch before it is signalled, and a PID that now belongs to another program is left alone. Should a process that runs from this run's scratch folder have another start time than the record, cleanup stops nothing, removes nothing, says so and exits 1. It never removes anything under `.verify/`. It ends by printing the evidence folder and how many files it holds.

Run it after every attempt, failed ones too. Clean up only a run you launched: with several live, name yours with `--run <id>`.

`control-foundry runs` lists this checkout's runs and what became of each: `launching`, `live`, `cleaned`, `expired` (it reached its time limit and cleaned itself up), `failed` (launch failed and cleaned up after itself) or `stale` (its processes died without a cleanup). `control-foundry cleanup --stale` clears away every stale run of this checkout. It never stops a run that is still running, because that run may be another agent's: it names it and leaves it alone. Evidence folders of old runs stay until somebody deletes them by hand.

## Two runs side by side

Two runs can be live at once, in one checkout or in several. Each has its own run id, its own ports from the operating system, its own three processes, its own scratch folder under the system's temporary folder and its own evidence folder. Nothing is shared and no port is fixed.

With one live run in the checkout, every command finds it. With several, the helper refuses to guess: pass `--run <id>` or set `VERIFY_FOUNDRY_RUN`. Drive and clean up only a run you launched. A command without `--run` takes the one live run, whoever launched it: if another agent may be using this checkout, name your run on every command, `cleanup` too.

Give one run one command at a time. Each step measures what the controller did while that step ran, so two commands at once against the same run spoil each other's steps.

## What the stand-ins do that AWS does not

A run proves the controller's own behavior. These parts come from the stand-ins and stay unverified until a live check covers them:

- The controller is built for this computer. The deployed one is the Linux ARM64 zip from `task build`, on the `provided.al2023` runtime.
- AWS calls go to the stand-in through `AWS_ENDPOINT_URL`, signed with keys nothing checks. The stand-in refuses every call outside the list in `docs/status-api.md`, but that list lives in `scripts/standin.py`, not in the role's policy in `infra/controller.tf`.
- The stand-in S3 takes requests with the bucket in the path and checks no signature. The controllers' prefixes are repeated in `scripts/party.py`, not read from the roles' policies. It pages after 2 keys and refuses a query or a condition it does not know. Whether AWS answers `403` or `404` for a missing key is set by hand, and nothing expires. Its refusal of any `PutObject` but a small clean JPEG is stricter than S3.
- The stand-in EC2 and Systems Manager change state when told, at once and consistently. The real ones take time and can lag.
- The stand-in Systems Manager refuses `SendCommand` with `InvalidInstanceId` unless the stand-in host is `running` and its agent is `online`. The controller turns that error into `409` `agent_offline`. The stand-in assumes the real Systems Manager answers that way for an agent that lost its connection, and for a host that is not running, instead of accepting the command and letting it time out. That is unverified until a live check.
- The stand-in agent that is `offline` is reported as `ConnectionLost` with a last ping 15 minutes old. The real record's other states and timings are not modelled.
- The join page is a fixed page with a certificate made for the run, which the controllers trust through `SSL_CERT_FILE`. The real one is nginx in front of Foundry with a public certificate.
- A record of another document, command or instance, a status the controller does not know, and a tag that is no command ID or no time are made with `world stop-command` and `world tag`. How one could come about on AWS is not modelled.
- Some answers that the controller guards against can't be made here: EC2's answer with no instance, two, another one, one with no state or with a state the controller does not know, or with more pages; and Systems Manager's agent record for another instance, two of them, one with more pages or one in a state the controller does not know. `internal/status/status_test.go` covers them.
- There is no Function URL in front of the controller on Lambda, so no `AWS_IAM` check and no signature: the caller is whatever `--caller` says, and an unsigned request is not refused.
- Nothing runs the idle check on a schedule: it runs when you say `idle-check`. The controller on Lambda is named `foundry-dev-controller` here, while the real rule invokes the prod one.
- Time passes only when you say so (`--launched-ago`, `--requested-ago`, `world idle-since`).

## Not covered

The controller stand-in records a stop request without running the shutdown
script. To test that script offline, run `python3 -m unittest tests.test_shutdown_script -v`
as a non-root user with Bash 4 or newer. The tests use a synthetic process
tree and stand-ins for host commands. For the rendered service, renewal
override and control scripts, follow the [offline host checks](../../../docs/host-contract.md#check-a-change-offline).

These need a live system. Say so; do not claim them from a run.

- AWS itself: the roles' permissions, the `AWS_IAM` Function URL, the site's signing, the `foundry-idle-stop` rule, the Lambda timeout, the log group and the alarms.
- The export on the host, its upload, the party bucket's settings and its lifecycle rules. [Host contract](../../../docs/host-contract.md#check-a-change-offline) covers the reader and both rendered stops.
- Running `foundry-stop` or `foundry-shutdown` through Systems Manager, stopping Foundry on the host, the reverse proxy, and certificate renewal.
- `task run`, `task host:status`, `task host:start`, `task host:stop`, `task host:proxy`, the Host control workflow and `scripts/live-checks.py`: all of them reach AWS or the real host.
- The Lobby's site, its `/foundry` page, sign-in and Member grants.
- `scripts/deploy.sh`, the Deploy workflow, `cmd/plandigest` inside a Deploy run, and any OpenTofu plan or apply.

The repo's checks cover what they can of these with their own stand-ins: `task ci`, `python3 -m unittest discover -s tests -v`, and the offline OpenTofu checks in `AGENTS.md`.

## Helpers

- `scripts/control-foundry`: the one command for everything above. `control-foundry --help` lists its commands.
- `scripts/party.py`: the stand-in bucket and the invented exports, and what a small JPEG must look like. `scripts/portrait_colors.go` reads a portrait's colors.
- `scripts/test_party.py` tests the S3 stand-in, `--expect-portrait` and `--expect-idle-stop-at` without a controller. Run `python3 .agents/skills/verify-foundry/scripts/test_party.py` after changing any of them.
- `scripts/standin.py`: the stand-ins, and the supervisor of the run's two controllers. Launch starts it with the run's paths; there is no reason to run it by hand. `python3 .agents/skills/verify-foundry/scripts/standin.py --help` lists what launch passes.

There is nothing to install and no lockfile to keep current: the scripts use only the Python standard library, `portrait_colors.go` only Go's, and the controller is built with the Go toolchain and the modules the repo already pins.

## When the controller changes

- A new AWS call: the stand-in answers only the operations it knows and refuses the rest, so the step shows the new call as `refused`. Add a method named `ec2_<Operation>`, `ssm_<Operation>` or `s3_<Operation>` to `AWSHandler` in `scripts/standin.py`, and remember the role's policy in `infra/controller.tf` needs the same call.
- A new route, state, answer or log field: add it to the matching file in `features/`, with the command that reaches it, the `--expect-...` options that check it and what it shows.
- A new setting: launch gives the controllers their settings in `controller_environment` in `scripts/standin.py`.
