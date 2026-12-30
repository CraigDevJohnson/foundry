# Status API

This is the controller's HTTP interface for The Lobby's Foundry Cabinet.
It reports the host's status and starts and stops the host
([ADR 0006](adr/0006-the-lobby-starts-and-stops-the-host.md)).
It can [keep an idle host on](#post-serverkeep-on) for another hour.
It also serves [party exports](#party-reads) while the host is off.
The same function runs the scheduled [idle check](#the-idle-check), which has
no route here.
`task host:start`, `task host:stop` and the Host control workflow
([operations](operations.md)) still work beside it.

This replaces the direct-invoke "Status API v1" (a JSON
`{"version":1,"action":"get_status",...}` payload sent with Lambda Invoke),
which was never deployed and is retired. [ADR 0005](adr/0005-the-lobby-calls-the-controller-through-a-function-url.md)
records why.

## Who calls it

The controller runs as one Lambda function per Lobby site environment,
`foundry-dev-controller` and `foundry-prod-controller`
([infra/controller.tf](../infra/controller.tf)). Each serves this interface at
the root of its own Function URL, which uses `AWS_IAM` auth and grants only
that environment's site role, `site-<env>-server`. The site signs each request
([the-lobby ADR 0006](https://github.com/CraigDevJohnson/the-lobby/blob/main/docs/adr/0006-signed-requests-to-tool-backends.md));
an unsigned request gets `403` from AWS and never reaches the controller.

The Lobby signs Members in and checks [their grants](../CONTEXT.md#operator)
before calling the controller. Only Members with `foundry-admin` may start,
stop or keep the host on. The controller does not check Member grants.

The site names the Member in the `X-Lobby-Member` header. Reads ignore it
and never log it. Start, stop and keep-on log it as who asked, but only when the
request was signed by this environment's site role (see [Who asked](#who-asked)).

The controller ignores query strings, every other header and every request
body but the stop's confirmation. No request can choose an instance, Region,
URL, AWS role or command: those come only from the function's configuration.

## `GET /server`

`200` with the host's status:

```json
{
  "state": "ready",
  "join_url": "https://foundry.craigdevjohnson.com/join",
  "started_at": "2026-10-13T18:00:00Z",
  "checked_at": "2026-10-13T18:03:12Z",
  "checks": {
    "host": "running",
    "agent": "online",
    "foundry": "responding",
    "stop": "none",
    "world": "test-world"
  }
}
```

- `state` is one of:

  | State | When |
  | --- | --- |
  | `stopped` | EC2 reports the host `stopped`. |
  | `starting` | EC2 reports `pending`. Or EC2 reports `running`, the join page has not answered 200 yet, and EC2 started the host less than 10 minutes ago. |
  | `ready` | EC2 reports `running`, no stop is under way, and the join page answered 200. Foundry also answers 200 in setup. Check `checks.no_world` before offering to join. |
  | `stopping` | EC2 reports `stopping` or `shutting-down`. Or EC2 reports `running` and a stop is under way: `checks.stop` is `in_progress`, or `succeeded` less than 15 minutes after the stop was sent, while the host powers off. |
  | `unresponsive` | EC2 reports `running`, the join page does not answer 200, and EC2 started the host 10 minutes ago or more, or gave no start time. The host is on but Foundry is not answering players: Foundry shows its license page after a rebuild, it crashed, or a stop shut it down but the host never powered off. |
  | `unknown` | EC2's state could not be read: a timeout, access denied, a provider error or a record that does not match. Or EC2 reports `running` and the stop recorded on the host could not be read (`checks.stop` is `unknown`), or was not checked because EC2 gave no start time (`not_checked`), so a stop may be under way. It is never guessed. |

  The 10 minutes count from EC2's `LaunchTime`, which EC2 resets on every
  start. The agent's state never changes `state`. A stop under way comes
  first: a running host is `stopping` then, whatever the join page answers.
- `join_url`: the join page players open, the configured `FOUNDRY_HTTPS_URL`.
  Always present.
- `started_at`: when EC2 last started the host (its `LaunchTime`), only while
  EC2 reports `pending` or `running` and gives a time. Left out otherwise.
- `checked_at`: when the observation finished.
- `checks` contains four observations about the host and, when known, whether
  a world is open.

  | Check | Values | Meaning |
  | --- | --- | --- |
  | `host` | `pending`, `running`, `stopping`, `stopped`, `shutting-down`, `unknown` | EC2's lifecycle state for the configured instance |
  | `agent` | `online`, `offline`, `unknown`, `not_checked` | Whether the Systems Manager agent is connected. A missing record is `unknown`, not `offline` |
  | `foundry` | `responding`, `unexpected_response`, `unreachable`, `unknown`, `not_checked` | Whether the join page answered HTTP 200 within the time and size limits |
  | `stop` | `none`, `in_progress`, `succeeded`, `failed`, `unknown`, `not_checked` | The stop recorded on the host, if it was sent since EC2 last started the host: none, still running (or being cancelled), done (Foundry is down and the host powers off a minute later), or failed, timed out or cancelled (the host stays on). A stop whose record Systems Manager no longer keeps is `none`: it can't still be running |
  | `world` | An ID, or left out | The open world's ID, only on a `ready` host |
  | `no_world` | `true`, or left out | A fresh sample found no world open on a `ready` host and no fresh positive count contradicts it |

  `agent`, `foundry` and `stop` are `not_checked` unless EC2 reports the host
  `running`; `stop` is also `not_checked` when a stop is recorded on the host
  but EC2 gave no start time to tell whether it was sent since.

  `world` is 1 to 64 lowercase letters, digits and hyphens, and starts with a
  letter or a digit. The two world fields are mutually exclusive. Neither
  appears in a start or stop response. [The open world](#the-open-world)
  has the rules.

Times are UTC in RFC 3339 with whole seconds. Reasons, raw provider errors,
page content, instance IDs and IP addresses are never in an answer.

`404` with `{"code": "no_server"}` when EC2 reports the configured instance
`terminated` or does not find it, for example in the middle of a rebuild.

### The open world

The controller reads the host's
[`foundry:world` tag](operations.md#connected-users) in its existing EC2 read.
Both status routes use only a sample taken since the current launch and
at most 30 seconds old when the observation finishes. A missing, unknown,
malformed, future or expired sample leaves both world fields out.
After a world opens or closes, the previous reading can last until the
next sample, normally ten seconds and at most 30.

On a `ready` host, a sample with an ID supplies `checks.world`. A sample with
an empty ID means Foundry reported `active` as `false`. It supplies
`checks.no_world` as `true` unless a fresh count is above zero. Zero alone
says nothing about the world. The controller still returns `join_url`.

The Lobby hides joining and sharing only while a confirmed `ready` reading
has `checks.no_world` set to `true`. A failed check, a stale reading or a new
response without the flag restores the usual link behavior. Older controllers
omit the flag. Older clients ignore it and still offer the link.

The ID is the name of the world's folder. The world's title is never in an
answer. [ADR 0010](adr/0010-name-the-open-world-in-a-tag-of-its-own.md) has the
reasons.

## `GET /admin/server`

This route answers like `GET /server` with three more optional fields.

On a `ready` host, `checks.users` is the number of users connected to the
active world, including the GM. For example, `"users": 0` means the host
observed zero connections. If the field is absent, show the count as unknown
and discard any previous value. A caller must never use the count to decide
whether to stop: a Member's stop needs the Member's confirmation.

`idle_stop_at` is when the [idle check](#the-idle-check) will stop the host if
nobody joins. The hour counts from the latest of the timer, a stop request
in this run and the last time somebody was connected. A successful
[`POST /server/keep-on`](#post-serverkeep-on) restarts the timer.

```json
{
  "state": "ready",
  "join_url": "https://foundry.craigdevjohnson.com/join",
  "started_at": "2026-10-13T18:00:00Z",
  "idle_stop_at": "2026-10-13T22:40:00Z",
  "checked_at": "2026-10-13T22:03:12Z",
  "checks": {
    "host": "running",
    "agent": "online",
    "foundry": "responding",
    "stop": "none",
    "world": "test-world",
    "users": 0
  }
}
```

It is present only when EC2 reports the host `running`, the idle timer is from
this start, no stop is under way and this answer itself finds the host idle,
by [the idle check's rule](#the-idle-check): its own count is fresh and zero,
the host's sample is fresh and found no world open, or the join page answered
something other than 200. It is absent when the answer can't tell, as when the
join page answers 200 with no fresh count and no fresh sample of no open world,
or the recorded stop can't be read. The checks run
every five minutes, so the time appears up to five minutes after the last user
left, and the stop follows it by up to five minutes. A time in the past means
the next check sends the stop if it still finds the host idle. Until that check
runs, a [keep-on](#post-serverkeep-on) still puts the stop off.

Only this route returns `last_run`. EC2 must report the host as `stopped` and
supply a `LaunchTime`. Both times are UTC in RFC 3339 with whole seconds.

```json
{
  "state": "stopped",
  "join_url": "https://foundry.craigdevjohnson.com/join",
  "last_run": {
    "started_at": "2026-10-13T18:00:00Z",
    "stop_requested_at": "2026-10-13T22:41:00Z",
    "stopped_by": "idle"
  },
  "checked_at": "2026-10-14T09:00:05Z",
  "checks": {
    "host": "stopped",
    "agent": "not_checked",
    "foundry": "not_checked",
    "stop": "not_checked"
  }
}
```

- `started_at` is EC2's `LaunchTime` for this run.
- `stop_requested_at` comes from `foundry:stop-requested`. The tag must hold a
  valid time at or after `started_at`.
- `stopped_by` comes from `foundry:stop-by` and requires `stop_requested_at`.
  The only values are `idle` for the idle check and `lobby` for a
  [stop](#post-serverstop) signed by this environment's site role. A missing,
  empty or unrecognized tag leaves this field out. No field names a Member.

The time records a stop request. Shutdown can still fail. Host control,
`task host:stop` and the EC2 console leave the tags alone. After one of those
stops, `last_run` shows only the start unless the controller recorded a stop
request earlier in the same run.

Only the configured site's IAM role session can read this route. The
controller checks the Function URL's verified caller before observing the
host. Other callers that reach the handler, including the local listener,
get `404` with `{"code":"not_found"}`. Request headers cannot grant access.

The Lobby checks the Member's `foundry-admin` grant before calling this
route. The status card uses `GET /admin/server` for admins and
`GET /server` for other players. Player, start and stop responses omit
`checks.users`, `idle_stop_at` and `last_run`. The deadline alone would reveal
that nobody is connected. The controller keeps the count, both world fields
and `last_run` out of its logs.

The [host sampler](operations.md#connected-users) checks for a non-negative
JSON integer up to `9007199254740991`, the largest safe integer in JavaScript.
The controller uses the tag from its existing EC2 read. It omits readings
from before this launch, in the future or more than 30 seconds old when
the observation finishes. It also omits missing or invalid readings. The
count never changes `state` or adds a request to the six-second observation.
The same tag can hold the last time the sampler saw somebody connected. Only
the idle timer uses that time, and no answer or log line gives it.

## Party reads

Only the configured site's role session can read these routes. As on
[`GET /admin/server`](#get-adminserver), the controller checks the caller
that the Function URL verified. Other callers that reach the handler,
including the local listener, get `404` with `{"code":"not_found"}` before
any S3 call. A request header cannot grant access. The Lobby checks the
Member's access to the group when it integrates these routes.

Both controllers use the same [private exports](../infra/README.md#party-storage).
A read works whether the host is on or off. It never observes, starts or
stops the host. A store failure returns `503` with `{"code":"unavailable"}`.
No response includes a bucket, object key, provider error, original portrait,
file name, world title, ownership, user or Foundry actor ID. Logs use
route patterns and omit the party data, world ID and export ID.

The site waits five seconds. The controller gives S3 reads four seconds.
Decoding a large portrait can take longer. Saving the JPEG has its own
one-second limit. If only the save fails, the controller can still serve
the JPEG after checking that the export is current. If the read deadline
has passed, the handler returns `503`. A later request can reuse the JPEG
only if the save finished.

[Lambda's ten-second limit](../infra/controller.tf) applies to the whole
invocation. If it ends the invocation before the save, the caller can get
a function error and the next read starts from the original again. That
can repeat and trigger the [controller alarm](operations.md#alerts).
Each successful shutdown export has a new ID, so even an unchanged
picture needs a fresh resize on the first read after each publication.

### `GET /parties`

`200` with `{"worlds":["test-world"]}`. Each entry is a [world ID](#the-open-world)
with a current export, including an export of an empty Party sheet.
An empty store returns `{"worlds":[]}`.

### `GET /parties/{world}`

`200` with the last complete export for that world. This example uses
invented characters.

```json
{
  "export": "c9491f50-391f-46e9-a955-8577665723e2",
  "exported_at": "2026-12-28T19:05:00Z",
  "members": [
    {
      "id": "m1",
      "name": "Skylark",
      "summary": "Level 5 dwarf cleric",
      "portrait": true,
      "companions": [{"id": "m1c1", "name": "Reed", "portrait": false}]
    }
  ]
}
```

- `world` has 1 to 64 lowercase ASCII letters, digits or hyphens. The
  first character is a letter or digit. An invalid world or a world with
  no export returns `404` with `{"code":"no_party"}`.
- `export` changes on each publication. It contains 1 to 40 ASCII letters,
  digits or hyphens. `exported_at` is the UTC export time in
  RFC 3339 format.
- `members` follows Party sheet order and holds up to 12 characters.
  An empty party has `"members":[]`. Each member has a `companions`
  array with zero to four entries. IDs run from `m1` to `m12` and
  from `m1c1` to `m1c4` for the first member's companions. They are
  meaningful only within this export.
- Each name has 1 to 80 characters. Names and summaries omit control
  characters and line breaks. A summary uses at most 80 characters.
  The summary has the form `Level 5 dwarf cleric`, with the ancestry and
  class in lowercase. If any part is unavailable, the member has no
  `summary` field. Companions never have one.
- `portrait` says whether the export contains a candidate image.
  Use the portrait route for the actual JPEG. A file with a valid
  signature can still fail to decode.

### `GET /parties/{world}/{export}/portraits/{id}`

`200` with `Content-Type: image/jpeg`. The body is a 384 by 384 pixel
JPEG with no metadata and at most 100,000 bytes. The controller crops a
tall image at the top center and a wide one at the center. On first read
it decodes one private original, makes the JPEG and caches it. The
Lambda adapter base64-encodes the binary response for the Function URL.
The HTTP client receives JPEG bytes.

The controller checks dimensions before decoding. Each side can have at
most 16,384 pixels. The pixel budget is 16,777,216 pixels, halved for
16-bit RGBA PNGs and progressive JPEGs to leave room for decoding on
Lambda. A picture outside those limits is treated as missing.

An invalid path component, a missing party, an older export, an unknown
member or companion, or a missing or invalid picture returns `404`
with `{"code":"no_portrait"}`. The controller verifies that the requested
export is current even when it already has a cached JPEG.

## `POST /server/start`

Starts a stopped host. The body is ignored. The stop recorded on the host
matters only while the host is running, so a stopped host starts whatever
that record says, even when Systems Manager no longer keeps it.

- `202` with the status, in the shape of `GET /server`, when EC2 accepted the
  start: `state` `starting`, `checks.host` as EC2 reported it after the start
  (normally `pending`), the other checks `not_checked`, and no `started_at`
  yet. Foundry starts with the host.
- `200` with the current status when there is nothing to start: the host is
  `pending` or `running` with no stop under way, whatever its `state`. A start
  never restarts Foundry on a running host. The same goes when another start,
  such as the other site environment's, reached the host after it was seen
  stopped, whether EC2 then accepts this start for a host already starting
  or refuses it and a second look finds the host starting or running: the
  answer is `200` with `state` `starting` and the checks as for `202`.
- `409` with `{"code": "stopping"}` while the host is stopping or a stop is
  under way, including when EC2 refuses the start and a second look finds the
  host neither starting nor running, or can't tell. Start it once it is
  `stopped`.
- `404` with `{"code": "no_server"}` as for `GET /server`.
- `503` with `{"code": "status_unknown"}` when EC2's state could not be read,
  or EC2 reports the host `running` and the stop recorded on it could not be
  read or checked. `503` with `{"code": "start_failed"}` when EC2 refused the start for
  another reason or its answer didn't arrive in time. The start may have
  happened then, and the status shows it if so. Nothing is retried.

## `POST /server/stop`

Shuts Foundry down and powers the host off. A connection count cannot
establish that everyone has finished. The Member must confirm nobody is
playing on every stop request, even when the count is zero.

```json
{"nobody_playing": true}
```

A JSON object of at most 1 KiB whose `nobody_playing` is `true`; other fields
are ignored. Anything else answers `400` with
`{"code": "confirmation_required"}` before the host is observed.

- `202` with the status, `state` `stopping` and `checks.stop` `in_progress`,
  when the `foundry-stop` command was sent. It shuts Foundry down as
  `task host:stop` does, then powers the host off a minute later; EC2 stops
  it. Right after sending it, the controller records it on the host's tags,
  `foundry:stop-command`, `foundry:stop-requested` and `foundry:stop-by`, and
  the status follows it until the host stops. One write sets all three
  tags. `foundry:stop-by` is `lobby` when this environment's site
  role signed the request, and empty for any other caller. If the shutdown
  fails, the host stays on, `checks.stop` turns `failed` and the state follows
  the host again. If the tags can't be written, the answer is still `202` and
  the log says `sent_not_recorded`. The controller can't follow that stop or
  include it in `last_run`.
- `200` with the current status when there is nothing to stop: the host is
  already `stopped` or `stopping`, or a stop is under way. So a stop requested
  after another was sent answers this way and sends nothing. Two requests at
  the same moment, such as one from each site environment, can each send
  one. On the host only the first runs the shutdown; the second waits for it,
  or finds its success if it arrives just after, and ends the same way, so
  the status shows the stop whichever of the two it records.
- `409` with `{"code": "starting"}` while EC2 reports the host `pending`.
  Stop it once it is running.
- `409` with `{"code": "agent_offline"}` when the host has no connected
  Systems Manager agent to send the stop to, for example in the first minute
  after it booted. Nothing was sent.
- `404` with `{"code": "no_server"}` as for `GET /server`.
- `503` with `{"code": "status_unknown"}` when EC2's state, or the stop
  recorded on the host, could not be read or checked, or EC2 gave no start
  time for the running host: a second stop could overlap the first, or the
  status couldn't follow this one, so none is sent. `{"code": "stop_failed"}`
  when Systems Manager refused the command for another reason or its answer
  didn't arrive in time.
  The command may have been sent then, but without its ID the controller
  can't record it, so `checks.stop` doesn't show it and the status follows
  the host until it powers off. The controller retries nothing; a second
  stop the Member asks for waits on the host for the first and ends the same
  way.

A stop is End session and takes no backup of its own; the next scheduled
snapshot holds the finished session. The command has a 60-second
delivery timeout and gives the shutdown 5 minutes to run. AWS's documentation
differs on when an undelivered command expires: SendCommand's reference says
one that hasn't started within the delivery timeout won't run, and Systems
Manager's user guide adds the 5 minutes to that. So a stop the agent misses
ends, at the latest, about 6 minutes after it was sent, as `failed`, and
`checks.stop` is `in_progress`, so the host shows `stopping`, until then.

## `POST /server/keep-on`

Puts off the [idle stop](#the-idle-check). The 60 minutes start again from this
request ([ADR 0012](adr/0012-keep-the-host-on-for-an-hour-from-the-press.md)).
The body is ignored. As on [`GET /admin/server`](#get-adminserver), only the
configured site's IAM role session can use this route. Other callers that reach
the handler, including the local listener, get `404` with
`{"code":"not_found"}` before the host is observed.

The controller observes the host once. If `GET /admin/server` would return
`idle_stop_at` for that observation, the controller writes the request time
to `foundry:idle-since`. A deadline in the past still qualifies. The controller
makes one attempt per AWS call, including the reads.

- `200` with the status in the shape of `GET /admin/server`, when the tag was
  written. `idle_stop_at` is 60 minutes after the request. Another request
  gives another 60 minutes from its own time. There is no cap.
- `409` with `{"code": "not_idle"}` when there is no idle stop to put off. The
  host is not `running`, a stop is under way, somebody is connected, no timer
  runs yet, or the observation can't tell whether anyone is connected. Nothing
  is written.
- `404` with `{"code": "no_server"}` as for `GET /server`.
- `503` with `{"code": "status_unknown"}` when the controller can't read the
  host or the recorded stop. Nothing is written.
- `503` with `{"code": "keep_on_failed"}` when EC2 refuses the tag or its
  answer doesn't arrive in time. After a timeout, read `GET /admin/server`
  to check whether the timer changed.

If an idle check had already decided to stop the host when the request
arrived, it still sends the stop, even after a `200` response.

## The idle check

Nobody asks for this one. The EventBridge rule `foundry-idle-stop` invokes the
prod controller every five minutes with `{"foundry": "idle-check"}` as the
whole event ([ADR 0009](adr/0009-stop-a-forgotten-host-after-an-idle-hour.md)).
A Function URL request always arrives inside an event of its own, so no
request can run the check.

The check observes the host once, as a stop does, and does at most one thing:

| Verdict | When | Action |
| --- | --- | --- |
| `off` | EC2 reports the host in any state but `running` | `none` |
| `stopping` | A stop is under way, as for `state` `stopping` | `none` |
| `busy` | The count is fresh and above zero | `clear_timer`, if one runs |
| `idle` | The count is fresh and zero, or the host's sample is fresh and found no world open, or the join page gave a complete answer within the size limit with a status other than 200, as when Foundry is down behind nginx | `start_timer`, or `send_stop` once the timer is 60 minutes old |
| `unreadable` | Anything else: EC2 or the recorded stop can't be read, EC2 gave no start time, the join page doesn't answer, or the join page answers 200 with no fresh count and no fresh sample of no open world | `clear_timer`, if one may run |

The timer is the host's `foundry:idle-since` tag, in RFC 3339 UTC. An empty
value means no timer. A time from before EC2's `LaunchTime` doesn't count. When
the stop recorded on the host is from this start and later than the timer, the
60 minutes count from that stop. [`POST /server/keep-on`](#post-serverkeep-on)
sets the same timer to the request time.

The 60 minutes also count from the last time the host saw somebody connected,
when that is later than both. So a visit between two checks, or play while the
rule was off, starts the hour again. The time comes from the host's
[`foundry:users` tag](operations.md#connected-users) and counts however old the
count beside it is. The controller ignores a time that is malformed, from
before EC2's `LaunchTime` or later than the observation, and still reads the
count. The check never writes this time to the timer.

No world open comes from the host's
[`foundry:world` tag](operations.md#connected-users), in its form without an
ID. The join page can't show it: Foundry answers that page with 200 while no
world is open. The tag counts as the count does, for 30 seconds and only from
this start. The check ignores the tag's other forms.

`send_stop` first writes the timer again with the time of this check, and sends
nothing if that write fails. A stop that fails in any way, even one that was
sent and never recorded, is therefore tried again only after another 60
minutes. It then sends `foundry-stop` and records it as `POST /server/stop`
does, with `idle` in `foundry:stop-by`. The status shows `stopping` and then
`stopped`. The command's Systems Manager comment says the idle check sent it.

## Who asked

Each start, stop and keep-on writes a `start`, `stop` or `keep_on` log line with
what happened (`outcome`) and who asked. `caller` is the identity AWS verified for the
request's signature, from the Function URL's request context: for the site,
`arn:aws:sts::<account>:assumed-role/site-<env>-server/<session>`; for an
operator calling with the admin profile, their own role session. When the
caller is the role in `FOUNDRY_SITE_ROLE_ARN`, the line also carries `member`,
the Member the site named in `X-Lobby-Member`, or `unreadable` when that is not
a plain email address. Any other caller's `X-Lobby-Member` is ignored. On a
developer's computer there is no request context, and `caller` is `local`. A
stop the [idle check](#the-idle-check) sent has the caller `idle-stop`. A
stop refused for its missing confirmation is logged too, with the outcome
`confirmation_required`. A keep-on from any caller but the site's role session
writes no `keep_on` line.

## Other routes

- `GET /healthz` answers `204` with no body and observes nothing. The
  post-deploy check in [infra/README.md](../infra/README.md) calls it signed.
- An unknown path answers `404` with `{"code": "not_found"}`.
- A known path asked with another method answers `405` with
  `{"code": "method_not_allowed"}` and an `Allow` header: `GET, HEAD` for
  `/server`, `/admin/server`, the party routes and `/healthz`, `POST` for
  `/server/start`, `/server/stop` and `/server/keep-on`.
  `HEAD` is answered like `GET`, without the body.

Every answer carries `Cache-Control: no-store`, and every JSON body
`Content-Type: application/json`.

## How it observes

1. EC2 `DescribeInstances` for the configured instance only, which also gives
   its tags.
2. If EC2 reports it `running`, at the same time and independently of each
   other: Systems Manager `DescribeInstanceInformation` for that instance, an
   HTTPS `GET` of the join page, and, when the host's tags record a stop sent
   since EC2's `LaunchTime`, Systems Manager `GetCommandInvocation` for that
   command on that instance, which decides `checks.stop`. Systems Manager may
   have no record of a command for a short while after it is sent: for 2
   minutes that counts as `in_progress`, and after that as `unknown`. From 10
   minutes after it was sent, when no stop can still be running, a missing
   record means Systems Manager's history has expired, and it counts as
   `none`. A tag
   that is not a command ID or a time, or a record for another command,
   instance or document, is `unknown`. The controller never lists commands:
   `ListCommands` would show every command sent in the account, with its
   parameters.

They are taken during one request, not as an atomic snapshot. The whole
observation is bounded at 6 seconds, because the site's client gives up at 7
and its router at 8; each provider call and the probe keep their own 3-second
limit. A change gets 6 seconds in all, with at most 4 for the observation.
The call to write the idle timer gets up to 2 seconds. A stop that was sent is
then recorded on the host's tags with 2 seconds of its own, even when those 6
are spent, because only a recorded stop can be followed. A start EC2 refused
for the host's state looks at the host again with `DescribeInstances` inside
the same 6 seconds. The Lambda timeout is 10 seconds. A call cut off by the bound reports `unknown` (or `unreachable` for
the probe), never a guess.

The probe verifies TLS, follows no redirects and reads at most 64 KiB of the
body, which it discards. Only HTTP 200 within those limits is `responding`; a
redirect (such as to the license page), another status or a larger body is
`unexpected_response`.

## Logs

The controller writes JSON lines to standard error, which Lambda sends to the
function's log group. Each `GET /server` writes a `status` line with the
reported state, each check and its reason, the join page's HTTP status and the
agent's last ping. When the probe sees a certificate, `certificate_expires`
gives its expiry in UTC.

Each start and stop writes a `start` or `stop` line ([Who
asked](#who-asked)) with its outcome (`started`, `started_elsewhere`, `sent`,
`sent_not_recorded`, `unchanged`, `confirmation_required`,
`refused_stopping`, `refused_starting`, `refused_agent_offline`,
`no_server`, `status_unknown` or `failed`, with the error), the host and stop
checks with their reasons, EC2's state after a start and the stop's command
ID. A `refused_stopping` start whose second look at the host failed is a
warning and says why. Each keep-on writes a `keep_on` line in the same form. Its
outcome is `kept_on`, `refused_not_idle`, `no_server`, `status_unknown` or
`failed`, with the error. Reasons are fixed categories: `observed`, `no_record`,
`unexpected_record`, `unexpected_state`, `access_denied`, `timeout`,
`canceled`, `provider_error`, `unexpected_status`, `response_too_large`,
`tls_error`, `network_error`, `response_error`, `host_not_running`,
`host_unknown` and `no_launch_time`. The controller logs a `status` warning
when it cannot read EC2 or when [certificate renewal is due](operations.md#certificate-renewal)
(`certificate=renewal_due`).

Each idle check writes one `idle_check` line with its `verdict`, its `action`,
and the same checks and reasons as a `status` line. It never holds the count or
the open world.
A stop it sends writes a `stop` line too. There an agent that is offline is
`failed`, not `refused_agent_offline`, because nobody is there to read a
refusal.

Every request also writes a `request` line with the method, the route
pattern (never the path), the status code and the time taken. No line carries
a header or a body, and only a `start`, `stop` or `keep_on` line carries the
Member.

Party warnings use the message `party` and a fixed `outcome`.
`invalid_export` means the footer or its layout failed validation.
`unavailable` means the controller could not complete a read.
`portrait_unusable` means it could not make a safe JPEG from the original.
`portrait_not_kept` means the cache write failed.

For a failed start, stop or keep-on (`failed`) and a sent stop that the controller
could not record (`sent_not_recorded`), the same line includes one
[embedded metric](https://docs.aws.amazon.com/AmazonCloudWatch/latest/monitoring/CloudWatch_Embedded_Metric_Format_Specification.html).
It counts one `ChangeFailed` in the `Foundry` namespace. CloudWatch groups
the count separately by `Action` (`start`, `stop` or `keep_on`) and by `FunctionName`
from Lambda's `AWS_LAMBDA_FUNCTION_NAME`. The [alarm](operations.md#alerts)
uses the function count so a failure alerts only its own environment.
Caller, Member and command ID stay out of the metric dimensions. Successes
and refusals emit no metric.

An `unreadable` idle check, and one that couldn't write its timer, counts one
`IdleCheckFailed` in the same namespace, by `FunctionName`. An `unreadable`
check in the first 10 minutes after a start counts nothing, because the host
may still be booting.

## Configuration

The first three settings are required:

| Variable | Deployed value |
| --- | --- |
| `FOUNDRY_AWS_REGION` | `us-west-2` |
| `FOUNDRY_INSTANCE_ID` | The host's instance ID, from `aws_instance.host`, so a rebuild updates it |
| `FOUNDRY_HTTPS_URL` | `https://foundry.craigdevjohnson.com/join` |
| `FOUNDRY_SITE_ROLE_ARN` | `arn:aws:iam::<account>:role/site-<env>-server`, the environment's site role. If unset, admin reads, party reads and keep-on requests are refused and the controller logs no Member. |
| `FOUNDRY_PARTY_BUCKET` | `foundry-party-<account-id>`, shared by both controllers. If unset, the party routes return `404 not_found`. |

The URL must be exactly `https://host[:port]/join`, with no credentials, query
or fragment, and the role an IAM role ARN. A missing or invalid setting stops
the controller before it serves: it logs `invalid_configuration` with the
setting's name and exits with status 1. On Lambda that is an init error, which
the function's `foundry-<env>-controller-failing` alarm counts. AWS credentials
come from the SDK's standard chain: the function's role on Lambda, your own
locally.

The runtime needs `ec2:DescribeInstances`, `ssm:DescribeInstanceInformation`
and `ssm:GetCommandInvocation` to observe, `ec2:StartInstances` on the host to
start it, `ssm:SendCommand` on the host and the `foundry-stop` document and
`ec2:CreateTags` on the host for `foundry:stop-command`, `foundry:stop-requested`,
`foundry:stop-by` and `foundry:idle-since`. The idle check and a keep-on both
write the last one. Both controllers have these permissions, so either site can
keep the one host on. The runtime writes to its own log group.
It can't call `ec2:StopInstances` or send any other command.

Party reads need `s3:ListBucket` with a prefix under `exports/` and
`s3:GetObject` there. The only write is `s3:PutObject` under
`exports/small/` for a resized portrait.

## Running it locally

`task run` serves the same interface at `http://127.0.0.1:8083` with the
credentials in your environment. Reading the status changes nothing:

```sh
AWS_PROFILE=workloads-readonly task run
curl -s http://127.0.0.1:8083/server
```

The three required settings default to `us-west-2`, the host found by its
`Name=foundry` and `project=foundry` tags, and the join page; set any of them
to override it. `POST /server/start` and `POST /server/stop` change the real
host with your credentials, so they need an admin profile and Craig's approval
like any other change; `workloads-readonly` is refused. `POST /server/keep-on`
answers `404` there, whatever the credentials. `FOUNDRY_ADDR` changes the address,
which must be a loopback address such as `127.0.0.1:9000`: the server has no
sign-in, so it refuses to start on an address another computer could reach.
It answers only requests addressed to `localhost` or a loopback address
(`421` with `{"code": "not_local"}` otherwise) and refuses a browser's
cross-origin `POST` with `403`, so a web page open on your computer can't use
your credentials through it; curl is unaffected. The Lobby's site can't
call it from a developer's computer: sign-in is disabled there, so the site's
`/api/foundry/server` answers `401` before it calls any backend. Ask the
controller directly, as above.

## Build and checks

`task ci` scans for secrets, checks formatting, runs vet and the race tests,
builds the Lambda artifact and scans it with govulncheck. The tests use fake
providers and local test servers, never AWS. `task build` writes
`dist/bootstrap` and `dist/bootstrap.zip`: one static Linux ARM64 executable
named `bootstrap` at the zip's root, for the `provided.al2023` runtime. The
same source gives the same zip, so a plan with no code change reports no
change to the function. Build output is ignored by Git.
