# Keep the host on for another hour

Only the configured site can put off the [idle stop](./idle-stop.md). `POST /server/keep-on` restarts the 60 minutes from the request and returns the new deadline. It works whenever the site's signed `GET /admin/server` would give an `idle_stop_at`, even one that has passed.

## Sub-features

- `keep-on-idle` answers `200` with the admin status and an `idle_stop_at` 60 minutes after the request, and writes `foundry:idle-since` once. The next admin read gives the same time, and the next idle check sends nothing.
- `keep-on-again` counts another 60 minutes from a second request.
- `keep-on-overdue` puts off a stop whose time has passed, when no check has run since.
- `keep-on-not-idle` answers `409` with `{"code":"not_idle"}` when there is no idle stop to put off: the host is stopped, starting or stopping, a stop is under way, somebody is connected, or no timer runs.
- `keep-on-no-server` answers `404` with `{"code":"no_server"}`.
- `keep-on-status-unknown` answers `503` with `{"code":"status_unknown"}` when EC2 or the recorded stop could not be read.
- `keep-on-failed` answers `503` with `{"code":"keep_on_failed"}` when the tag can't be written, asks EC2 once, and counts one `ChangeFailed`.
- `keep-on-site-only` answers `404` with `{"code":"not_found"}` to any caller but the site's role session, on Lambda and on the local port, before any AWS call.
- `keep-on-method` answers another method with `405` and `Allow: POST`.
- `keep-on-who-asked` writes a `keep_on` log line with the outcome, the caller and the Member.

## How to get to it (user POV)

- An admin asks on The Lobby's Foundry page. The site sends a signed `POST /server/keep-on` to the controller's Function URL and names the Member in `X-Lobby-Member`. Drive this entry point with `control-foundry invoke`.
- An operator who sends the same request to `task run`, on port 8083 of this computer, gets `404`. Never send that port a request to verify. Drive this entry point with `control-foundry request`, which asks the run's own local port.

## Driving it with control-foundry

Preconditions:

- A run is live and `control-foundry doctor` exits 0.
- `control-foundry world reset` has run.

- **Check before.** The host runs, nobody is connected, and the timer is 20 minutes old. The admin read gives a time 60 minutes after that timer and exits 0. The `expect` exits 1.

```sh
control-foundry world reset
control-foundry world host running --launched-ago 3h
control-foundry world idle-since 20m
control-foundry world tag foundry:users "$(date +%s):0"
control-foundry invoke GET /admin/server --caller site --label "keep-on-idle before" --expect-status 200 --expect-state ready --expect-idle-stop-at timer --expect-calls CreateTags=0
control-foundry expect --label "keep-on-idle before" --world host=running,idle-since=set,stop-command=none --calls CreateTags=1,SendCommand=0 --log keep_on:outcome=kept_on
```

- **Keep it on.** A Member presses the button. The command exits 0. The controller writes one tag with the request time. The answer's `idle_stop_at` is 60 minutes later.

```sh
control-foundry world tag foundry:users "$(date +%s):0"
control-foundry invoke POST /server/keep-on --caller site --member member@example.com --label "keep-on-idle keep-on-who-asked" --expect-status 200 --expect-state ready --expect-idle-stop-at request --expect-body '"users":0' --expect-absent last_run --expect-calls DescribeInstances=1,CreateTags=1,SendCommand=0 --expect-call CreateTags:ResourceId.1=i-0123456789abcdef0,Tag.1.Key=foundry:idle-since --expect-log 'keep_on:outcome=kept_on,level=INFO,caller=arn:aws:sts::123456789012:assumed-role/site-dev-server/verify-foundry,member=member@example.com'
```

- **Check after.** Read the time back, as an admin and as players do, let the schedule run, and repeat the first check. All commands exit 0. The admin read gives the time of the tag that the request wrote, and nothing has written the tag since.

```sh
control-foundry world tag foundry:users "$(date +%s):0"
control-foundry invoke GET /admin/server --caller site --label "keep-on-idle after" --expect-status 200 --expect-state ready --expect-idle-stop-at timer --expect-calls CreateTags=0
control-foundry invoke GET /server --caller site --label "keep-on-idle after" --expect-status 200 --expect-state ready --expect-absent idle_stop_at --expect-absent users
control-foundry idle-check --label "keep-on-idle after" --expect-calls CreateTags=0,SendCommand=0 --expect-log idle_check:verdict=idle,action=none
control-foundry expect --label "keep-on-idle after" --world host=running,idle-since=set,stop-command=none --calls CreateTags=1,SendCommand=0 --log keep_on:outcome=kept_on --never-logged users
```

- **Press again.** The same request counts from its own time. The body says something else and changes nothing. The command exits 0.

```sh
control-foundry world tag foundry:users "$(date +%s):0"
control-foundry invoke POST /server/keep-on --caller site --member member@example.com --json '{"minutes": 600}' --label keep-on-again --expect-status 200 --expect-idle-stop-at request --expect-calls CreateTags=1 --expect-log keep_on:outcome=kept_on
```

- **The time has passed.** The timer is 61 minutes old, and no check has run since the hour ended. Without the request, the next check sends the stop, as [Idle stop](./idle-stop.md) shows. The `expect` labelled `before` exits 1. All other commands exit 0.

```sh
control-foundry world reset
control-foundry world host running --launched-ago 3h
control-foundry world idle-since 61m
control-foundry world tag foundry:users "$(date +%s):0"
control-foundry invoke GET /admin/server --caller site --label "keep-on-overdue before" --expect-status 200 --expect-idle-stop-at timer --expect-calls CreateTags=0
control-foundry expect --label "keep-on-overdue before" --world host=running,idle-since=set,stop-command=none --calls CreateTags=1,SendCommand=0 --log keep_on:outcome=kept_on --log idle_check:verdict=idle,action=none
control-foundry invoke POST /server/keep-on --caller site --member member@example.com --label keep-on-overdue --expect-status 200 --expect-idle-stop-at request --expect-calls DescribeInstances=1,CreateTags=1,SendCommand=0 --expect-log keep_on:outcome=kept_on
control-foundry world tag foundry:users "$(date +%s):0"
control-foundry invoke GET /admin/server --caller site --label "keep-on-overdue after" --expect-status 200 --expect-idle-stop-at timer --expect-calls CreateTags=0
control-foundry idle-check --label "keep-on-overdue after" --expect-calls CreateTags=0,SendCommand=0 --expect-log idle_check:verdict=idle,action=none
control-foundry expect --label "keep-on-overdue after" --world host=running,idle-since=set,stop-command=none --calls CreateTags=1,SendCommand=0 --log keep_on:outcome=kept_on --log idle_check:verdict=idle,action=none
```

- **Nothing to put off.** Ask while the host is stopped, starting and stopping, then while it runs with no timer and with two users connected, and last while a stop is under way. Each request exits 0 with its own `409` and log line, and writes no tag.

```sh
control-foundry world reset
control-foundry invoke POST /server/keep-on --caller site --label "keep-on-not-idle stopped" --expect-status 409 --expect-code not_idle --expect-calls DescribeInstances=1,CreateTags=0 --expect-log keep_on:outcome=refused_not_idle,host=stopped
control-foundry world host pending
control-foundry invoke POST /server/keep-on --caller site --label "keep-on-not-idle starting" --expect-status 409 --expect-code not_idle --expect-calls DescribeInstances=1,CreateTags=0 --expect-log keep_on:outcome=refused_not_idle,host=pending
control-foundry world host stopping
control-foundry invoke POST /server/keep-on --caller site --label "keep-on-not-idle stopping" --expect-status 409 --expect-code not_idle --expect-calls DescribeInstances=1,CreateTags=0 --expect-log keep_on:outcome=refused_not_idle,host=stopping
control-foundry world host running --launched-ago 3h
control-foundry world tag foundry:users "$(date +%s):0"
control-foundry invoke POST /server/keep-on --caller site --label "keep-on-not-idle no timer" --expect-status 409 --expect-code not_idle --expect-calls DescribeInstances=1,CreateTags=0 --expect-log keep_on:outcome=refused_not_idle,host=running
control-foundry world idle-since 20m
control-foundry world tag foundry:users "$(date +%s):2"
control-foundry invoke POST /server/keep-on --caller site --label "keep-on-not-idle connected" --expect-status 409 --expect-code not_idle --expect-calls DescribeInstances=1,CreateTags=0 --expect-log keep_on:outcome=refused_not_idle,host=running
control-foundry expect --label "keep-on-not-idle" --world idle-since=set --calls CreateTags=0 --log keep_on:outcome=refused_not_idle --never-logged users
control-foundry invoke POST /server/stop --caller site --json '{"nobody_playing": true}' --label "keep-on-not-idle stop sent" --expect-status 202 --expect-calls SendCommand=1,CreateTags=1 --expect-log stop:outcome=sent
control-foundry world tag foundry:users "$(date +%s):0"
control-foundry invoke POST /server/keep-on --caller site --label "keep-on-not-idle stop under way" --expect-status 409 --expect-code not_idle --expect-calls DescribeInstances=1,CreateTags=0 --expect-log keep_on:outcome=refused_not_idle,stop=in_progress
```

- **Read failures.** Systems Manager fails to read the stop from the previous step. Then EC2 fails to read the host. Neither call is retried, even for a 500. Finally the host has a malformed stop record. All commands exit 0 and no timer changes.

```sh
control-foundry world fault GetCommandInvocation InternalServerError --http 500
control-foundry invoke POST /server/keep-on --caller site --label "keep-on-status-unknown stop read" --expect-status 503 --expect-code status_unknown --expect-calls DescribeInstances=1,GetCommandInvocation=1,CreateTags=0,SendCommand=0 --expect-log keep_on:outcome=status_unknown,stop=unknown
control-foundry world reset
control-foundry world host running --launched-ago 3h
control-foundry world idle-since 20m
control-foundry world fault DescribeInstances InternalError --http 500
control-foundry invoke POST /server/keep-on --caller site --label "keep-on-status-unknown host read" --expect-status 503 --expect-code status_unknown --expect-calls DescribeInstances=1,CreateTags=0,SendCommand=0 --expect-log keep_on:outcome=status_unknown,host=unknown
control-foundry world fault DescribeInstances UnauthorizedOperation --http 403
control-foundry invoke POST /server/keep-on --caller site --label "keep-on-status-unknown host" --expect-status 503 --expect-code status_unknown --expect-calls DescribeInstances=1,CreateTags=0 --expect-log keep_on:outcome=status_unknown,level=WARN,host_reason=access_denied
control-foundry world fault DescribeInstances ok
control-foundry world tag foundry:stop-command not-a-command-id
control-foundry world tag foundry:users "$(date +%s):0"
control-foundry invoke POST /server/keep-on --caller site --label "keep-on-status-unknown stop" --expect-status 503 --expect-code status_unknown --expect-calls DescribeInstances=1,CreateTags=0 --expect-log keep_on:outcome=status_unknown,level=WARN,stop=unknown
```

- **No host.** EC2 does not find the instance. Both commands exit 0.

```sh
control-foundry world host absent
control-foundry invoke POST /server/keep-on --caller site --label keep-on-no-server --expect-status 404 --expect-code no_server --expect-calls DescribeInstances=1,CreateTags=0 --expect-log keep_on:outcome=no_server
```

- **Tag not written.** EC2 refuses the tag, then fails with an error that the AWS client would try again. Each request asks EC2 once and counts one failure. Then the admin read gives the old time. All commands exit 0.

```sh
control-foundry world reset
control-foundry world host running --launched-ago 3h
read -r SINCE STOP_AT <<< "$(python3 -c "import datetime as d; n = d.datetime.now(d.timezone.utc); print(*((n + d.timedelta(minutes=m)).strftime('%Y-%m-%dT%H:%M:%SZ') for m in (-20, 40)))")"
control-foundry world tag foundry:idle-since "$SINCE"
control-foundry world fault CreateTags UnauthorizedOperation --http 403
control-foundry world tag foundry:users "$(date +%s):0"
control-foundry invoke POST /server/keep-on --caller site --member member@example.com --label "keep-on-failed refused" --expect-status 503 --expect-code keep_on_failed --expect-calls CreateTags=1 --expect-log keep_on:outcome=failed,level=ERROR,member=member@example.com,ChangeFailed=1,Action=keep_on,FunctionName=foundry-dev-controller
control-foundry world fault CreateTags InternalError --http 500
control-foundry world tag foundry:users "$(date +%s):0"
control-foundry invoke POST /server/keep-on --caller site --label "keep-on-failed once" --expect-status 503 --expect-code keep_on_failed --expect-calls CreateTags=1 --expect-log keep_on:outcome=failed,level=ERROR,ChangeFailed=1,Action=keep_on
control-foundry world fault CreateTags ok
control-foundry world tag foundry:users "$(date +%s):0"
control-foundry invoke GET /admin/server --caller site --label "keep-on-failed after" --expect-status 200 --expect-body "\"idle_stop_at\":\"$STOP_AT\"" --expect-idle-stop-at timer
```

- **Not the site.** The other environment's site, an operator and an unsigned caller ask on Lambda, and an operator asks on the local port. The host is idle, so the site's own request would succeed. All commands exit 0. Each request gets `404` and makes no AWS call. The `expect` is also true before them.

```sh
control-foundry world reset
control-foundry world host running --launched-ago 3h
control-foundry world idle-since 20m
control-foundry world tag foundry:users "$(date +%s):0"
control-foundry invoke POST /server/keep-on --caller other-site --member member@example.com --label "keep-on-site-only other-site" --expect-status 404 --expect-code not_found --expect-calls none
control-foundry invoke POST /server/keep-on --caller operator --member member@example.com --label "keep-on-site-only operator" --expect-status 404 --expect-code not_found --expect-calls none
control-foundry invoke POST /server/keep-on --caller unsigned --member member@example.com --label "keep-on-site-only unsigned" --expect-status 404 --expect-code not_found --expect-calls none
control-foundry request POST /server/keep-on --header 'X-Lobby-Member: member@example.com' --label "keep-on-site-only local" --expect-status 404 --expect-code not_found --expect-calls none
control-foundry expect --label "keep-on-site-only" --world idle-since=set --calls none --never-logged keep_on --never-logged member@example.com
```

- **Another method.** Read the route instead of posting to it, on both entry points. Both commands exit 0.

```sh
control-foundry invoke GET /server/keep-on --caller site --label keep-on-method --expect-status 405 --expect-code method_not_allowed --expect-header 'Allow: POST' --expect-calls none
control-foundry request GET /server/keep-on --label keep-on-method --expect-status 405 --expect-code method_not_allowed --expect-header 'Allow: POST' --expect-calls none
```

## Gotchas

- A count lives for 30 seconds. Set `foundry:users` right before each request, as the blocks do. With an older count the answer is `409`, because the look can't tell whether anyone is connected.
- `--expect-idle-stop-at` reads the timer that the stand-in host holds after the answer. `timer` compares the answer's `idle_stop_at` with it. `request` also checks that the timer holds the time of this very request, to the second. An old timer passes the first and fails the second.
- Only `invoke` takes `--expect-idle-stop-at`, because the local port never gives the time.
- The local port answers `404` whatever the stand-in host looks like. It has no site to trust.
- A `200` proves a write only beside `CreateTags=1` for that request. The status alone looks the same after a plain admin read.
- A check that had already decided to stop the host when the request arrived still sends its stop. A run gives one command at a time, so that is not covered here.
