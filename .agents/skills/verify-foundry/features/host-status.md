# Host status

Host status lets a caller read what the host is doing: `GET /server` answers one `state` (`stopped`, `starting`, `ready`, `stopping`, `unresponsive` or `unknown`), the join page's address, when EC2 last started the host, and the four raw `checks`. A host EC2 does not have answers `404` with `no_server`. The Lobby's `/foundry` page shows this status to invited players.

## Sub-features

- `status-stopped` reports a host EC2 calls `stopped`, and checks nothing else.
- `status-starting` reports a `pending` host, or one `running` for under 10 minutes whose join page does not answer 200 yet.
- `status-ready` reports a `running` host with no stop under way whose join page answered 200.
- `status-unresponsive` reports a host `running` for 10 minutes or more, or with no start time, whose join page does not answer 200.
- `status-stopping` reports a host EC2 calls `stopping` or `shutting-down`.
- `status-unknown` reports that EC2 could not be read, and never guesses.
- `status-no-server` answers `404` with `{"code":"no_server"}` when EC2 has no such instance or it is `terminated`.
- `status-agent` shows the agent under `checks.agent` and never lets it change `state`.
- `status-answer` gives the join page's address in `join_url` and when the observation finished in `checked_at`, with every state.
- `status-probe` verifies the join page's certificate, follows no redirect, and gives up after 3 seconds or 64 KiB.
- `status-routes` answers `GET /healthz` with 204 and no observation, unknown paths with `404`, other methods with `405` and `Allow`, and every answer with `Cache-Control: no-store`.
- `status-private` ignores query strings, bodies and `X-Lobby-Member` on a read, and never logs them.

## How to get to it (user POV)

- Open The Lobby's `/foundry` page. The site sends a signed `GET /server` to the controller's Function URL. Drive this entry point with `control-foundry invoke`.
- An operator starts the controller with `task run` and reads `/server` with curl, on port 8083 of this computer. That port reads the real host, with real credentials: never send it a request to verify. Drive this entry point with `control-foundry request`, which asks the run's own local port.

## Driving it with control-foundry

Preconditions:

- A run is live and `control-foundry doctor` exits 0.
- `control-foundry world reset` has run, so the stand-in host is `stopped`.

- **Check before.** Check for a ready host while it is stopped. Run `control-foundry expect --label "status-ready before" --state ready --checks host=running,agent=online,foundry=responding,stop=none`. It exits 1 and reports `state is ready (saw stopped)`.
- **Stopped.** Read the status on the local port. Run `control-foundry request GET /server --label status-stopped --expect-status 200 --expect-state stopped --expect-checks host=stopped,agent=not_checked,foundry=not_checked,stop=not_checked --expect-absent started_at --expect-calls DescribeInstances=1,DescribeInstanceInformation=0,GetCommandInvocation=0`. It exits 0: one AWS call, `DescribeInstances`, and no join page request in the step.
- **Pending.** EC2 accepts a start. Run `control-foundry world host pending` and `control-foundry request GET /server --label status-starting --expect-state starting --expect-checks host=pending,agent=not_checked,foundry=not_checked,stop=not_checked --expect-body started_at --expect-calls DescribeInstances=1,DescribeInstanceInformation=0,GetCommandInvocation=0`. It exits 0, and the step lists no join page request.
- **Booting.** EC2 reports the host running before Foundry is up. Run `control-foundry world host running --launched-ago 2m`, `control-foundry world join-page down` and `control-foundry request GET /server --label status-starting --expect-state starting --expect-checks foundry=unreachable`. It exits 0.
- **Ready.** Foundry's join page answers. Run `control-foundry world join-page up` and `control-foundry request GET /server --label status-ready --expect-state ready --expect-checks host=running,agent=online,foundry=responding,stop=none --expect-body '"join_url":"https://127.0.0.1:' --expect-body '"checked_at":"20' --expect-body '"started_at":"20'`. It exits 0: `status-answer` is in the same answer. The step lists `GET /join -> 200` under join page requests.
- **Check after.** Repeat the first check. Run `control-foundry expect --label "status-ready after" --state ready --checks host=running,agent=online,foundry=responding,stop=none`. It exits 0.
- **Lambda entry.** Read the same status the way The Lobby's site does. Run `control-foundry invoke GET /server --member member@example.com --label status-ready --expect-status 200 --expect-state ready --expect-log status:state=ready` and `control-foundry expect --label status-private --via lambda --state ready --never-logged member@example.com`. Both exit 0: the read was logged, and a read never logs the Member. The second check is also true before the read; the first one is what shows the read was made and logged.
- **Unresponsive.** The host has been on for 15 minutes and nginx answers 502. Run `control-foundry world host running --launched-ago 15m`, `control-foundry world join-page bad-gateway` and `control-foundry request GET /server --label status-unresponsive --expect-state unresponsive --expect-checks foundry=unexpected_response --expect-log status:foundry_http_status=502`. It exits 0.
- **No start time.** EC2 gives no start time. Run `control-foundry world host running --no-launch-time` and `control-foundry request GET /server --label status-unresponsive --expect-state unresponsive --expect-absent started_at`. It exits 0.
- **Probe: redirect.** Foundry redirects to its license page. Run `control-foundry world host running --launched-ago 15m`, `control-foundry world join-page license` and `control-foundry request GET /server --label status-probe --expect-checks foundry=unexpected_response --expect-log status:foundry_http_status=302`. It exits 0. The join page requests list `GET /join -> 302` and no request for `/license`.
- **Probe: size, time and trust.** Try the other three limits. Run `control-foundry world join-page oversize` and `control-foundry request GET /server --label status-probe --expect-checks foundry=unexpected_response --expect-log status:foundry_reason=response_too_large`. Run `control-foundry world join-page slow` and `control-foundry request GET /server --label status-probe --expect-seconds 2.5-5.8 --expect-checks foundry=unreachable --expect-log status:foundry_reason=timeout`. Run `control-foundry world join-page untrusted` and `control-foundry request GET /server --label status-probe --expect-checks foundry=unreachable --expect-log status:foundry_reason=tls_error`. Each request exits 0.
- **Agent.** The agent goes offline while Foundry answers. Run `control-foundry world join-page up`, `control-foundry world agent offline` and `control-foundry request GET /server --label status-agent --expect-state ready --expect-checks agent=offline`. Run `control-foundry world agent absent` and `control-foundry request GET /server --label status-agent --expect-state ready --expect-checks agent=unknown`. Both requests exit 0: the agent never changes `state`.
- **Stopping.** EC2 reports the host stopping. Run `control-foundry world host stopping` and `control-foundry request GET /server --label status-stopping --expect-state stopping --expect-checks host=stopping,agent=not_checked,foundry=not_checked,stop=not_checked`. Run `control-foundry world host shutting-down` and `control-foundry request GET /server --label status-stopping --expect-state stopping --expect-checks host=shutting-down`. Both requests exit 0.
- **Unknown.** EC2 refuses the read. Run `control-foundry world reset`, `control-foundry world fault DescribeInstances UnauthorizedOperation --http 403` and `control-foundry request GET /server --label status-unknown --expect-status 200 --expect-state unknown --expect-checks host=unknown --expect-log status:host_reason=access_denied,level=WARN`. It exits 0.
- **Unknown: no answer.** EC2 does not answer in time. Run `control-foundry world fault DescribeInstances hang` and `control-foundry request GET /server --label status-unknown --expect-seconds 2.5-5.8 --expect-state unknown --expect-log status:host_reason=timeout`. It exits 0 after about 3 seconds. Clear the fault with `control-foundry world fault DescribeInstances ok`.
- **No server.** The instance is gone. Run `control-foundry world host absent` and `control-foundry request GET /server --label status-no-server --expect-status 404 --expect-code no_server`. Run `control-foundry world host terminated` and `control-foundry invoke GET /server --label status-no-server --expect-status 404 --expect-code no_server`. Both exit 0: the same answer for an instance EC2 does not find and for a terminated one, on both entry points.
- **Other routes.** Ask what is not the status. Run `control-foundry world reset`, then `control-foundry request GET /healthz --label status-routes --expect-status 204 --expect-header 'Cache-Control: no-store' --expect-calls none`, `control-foundry request GET /nowhere --label status-routes --expect-status 404 --expect-code not_found --expect-header 'Cache-Control: no-store' --expect-calls none`, `control-foundry request DELETE /server --label status-routes --expect-status 405 --expect-code method_not_allowed --expect-header 'Allow: GET, HEAD' --expect-header 'Cache-Control: no-store' --expect-calls none`, `control-foundry request GET //server --label status-routes --expect-status 404 --expect-code not_found --expect-calls none` and `control-foundry invoke GET /healthz --label status-routes --expect-status 204 --expect-header 'Cache-Control: no-store' --expect-calls none`. Each exits 0.
- **Private.** Send a query, a body and a Member with a read. Run `control-foundry request GET '/server?instance=i-fffffffffffffffff' --json '{"instance_id":"i-fffffffffffffffff"}' --header 'X-Lobby-Member: member@example.com' --label status-private --expect-status 200 --expect-state stopped --expect-calls DescribeInstances=1 --expect-log status:state=stopped` and `control-foundry expect --label status-private --never-logged member@example.com --never-logged i-fffffffffffffffff`. Both exit 0: the answer is a plain read of the stand-in host, the one `DescribeInstances` call names `i-0123456789abcdef0`, and nothing that was sent is in the logs. The second check is also true before the read; the first one is what shows the read was made and logged.

## Gotchas

- The 10 minutes count from EC2's start time. Set it with `--launched-ago`; a wait proves nothing here.
- `world host running` on a host that was not running sets the start time to now. A host already running keeps its start time until `--launched-ago` or `--no-launch-time` changes it.
- A stop recorded by an earlier recipe turns a running host `stopping` or `unknown`. Run `control-foundry world reset` first. The status with a stop under way is in [End session](./end-session.md).
- `slow` and `hang` make one request take about 3 seconds, the controller's own limit. The step is slow, not stuck. `--expect-seconds` allows for a busy computer up to just under the 6 seconds that a whole observation may take: a limit of 6 seconds or more fails it.
- `join_url` in an answer is the stand-in's `https://127.0.0.1:<port>/join`, not the address players use.
- `checks.foundry` `unreachable` with `foundry_reason=tls_error` while the join page is `up` means the controller does not trust the run's certificate. Launch proved that it did, so look at your change to the probe first, then run `control-foundry doctor`.
- `--never-logged` is true before anything was asked. It proves a read private only beside the request that sent the text, with its own `--expect-status` and `--expect-log`. Keep both steps.
- `HEAD` is answered like `GET` without a body, so `control-foundry request HEAD /server --label status-routes --expect-status 200` shows headers only.
