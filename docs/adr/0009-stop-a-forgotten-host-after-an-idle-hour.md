---
status: accepted
date: 2026-12-24
---

# Stop a forgotten host after an idle hour

The host stops by itself after 60 minutes with nobody connected. Craig
decided this on 2026-12-24
([the-lobby #265](https://github.com/CraigDevJohnson/the-lobby/issues/265)).
It reverses two earlier choices for this one purpose: "Use manual session
controls initially" in the first-release scope, and "No automatic shutdown",
which Craig chose on 2026-12-15 when the count was added
([#78](https://github.com/CraigDevJohnson/foundry/issues/78)).

A host left on all month costs $18.31, and a stopped one $6.05
([hosting baseline](../hosting-baseline.md#illustrative-hosting-cost)). Until
now the only guard was the `foundry-host-running-long` alarm, which emails
after 12 full hours and stops nothing.

A Member's stop doesn't change. It still needs `{"nobody_playing": true}`, and
the count doesn't replace that ([ADR 0006](0006-the-lobby-starts-and-stops-the-host.md)).

## How it decides

An EventBridge rule, `foundry-idle-stop`, invokes the prod controller every
five minutes with a fixed input. The controller observes the host once, as it
does for a stop, and gives what it saw one verdict:

| Verdict | When | What the check does |
| --- | --- | --- |
| `off` | EC2 doesn't report the host `running` | Nothing |
| `stopping` | A stop is under way | Nothing |
| `busy` | A fresh count above zero | Ends the timer |
| `idle` | A fresh count of zero, a fresh sample with no world open, or the join page answers something other than 200 | Starts the timer. Sends the stop once the timer is 60 minutes old |
| `unreadable` | Anything else | Ends the timer. Never stops the host |

The timer is one tag on the host, `foundry:idle-since`. Like the recorded
stop, it counts only if it is from the host's current start. When a stop was
sent in this start after the timer began, the 60 minutes count from that stop,
so a stop that failed is tried again an hour later and not every five minutes.
The check also restarts the timer before it sends a stop, and sends none if
that write fails, so the same holds for a stop that could not be sent or
recorded.

The stop is the one a Member sends: the same `foundry-stop` document, the same
record on the host's tags, and the same `stop` log line, with the caller
`idle-stop`. If Foundry doesn't shut down cleanly, the host stays on.

`GET /admin/server` gives the time as `idle_stop_at`, so Foundry Admin can say
when. [ADR 0012](0012-keep-the-host-on-for-an-hour-from-the-press.md) adds
`POST /server/keep-on`, which restarts the hour and returns the new time.

No world open counts as idle: Craig chose the same 60 minutes for it. The
join page can't show it. On the live host that page answered 200 with no world
open, and said that no game was started
([#106](https://github.com/CraigDevJohnson/foundry/issues/106)). So the check
takes it from the host's sampler, which writes the `foundry:world` tag without
an ID when Foundry's own status says that no world is open
([ADR 0010](0010-name-the-open-world-in-a-tag-of-its-own.md)). Like the count,
that sample counts for 30 seconds.

A join page that answers something other than 200 counts as idle too. nginx
answers 502 while Foundry is down, and nobody can join through a redirect.

A check that can't tell counts as a failure, except while the host boots.
Two in a row fire the `foundry-idle-check-failed` alarm, because a forgotten
host would then keep running.

## Considered options

- **An alarm only**, as before. Rejected: it tells somebody who then has to
  act, and by then the host has run for 12 hours.
- **A timer on the host.** Rejected: the host would need its own rule for when
  to power off, and a host whose timer broke would run on with nobody told.
  The controller already sends the clean stop and records it.
- **A route on the Function URL for the schedule.** Rejected: whoever may call
  the URL could then run the check. The input arrives as the function's whole
  event, and a request always arrives inside a Function URL event, so no
  request can be it.
- **Both controllers.** Rejected: they act on one host, so two checks at the
  same moment could each send a stop.
- **DynamoDB or SSM Parameter Store for the timer.** Rejected: a tag needs no
  new resource, and the check already reads the host's tags.

## Consequences

- The count is up to 30 seconds old, so somebody who joins in the last moment
  before the stop can be disconnected. They can start the host again.
- The check looks once every five minutes, and a look alone would miss somebody
  who connects and leaves in between. So the host also reports the last time it
  saw somebody connected, and the 60 minutes count from then when that is later
  than the timer ([#101](https://github.com/CraigDevJohnson/foundry/issues/101)).
  The same covers play while the rule was disabled. The host looks every ten
  seconds, so it can still miss a shorter visit. It forgets the time when it
  reboots. A person connected at a look is never stopped.
- Somebody preparing without being connected, such as a GM who is logged out
  of the world, counts as nobody.
- Foundry down for an hour on a running host counts as idle, after a crash or
  during maintenance. Maintenance that takes longer needs the rule disabled
  first ([operations](../operations.md#idle-stop)).
- EventBridge can deliver an event twice. Two checks at once can each send a
  stop, as two Members can, and the host's lock lets one of them run
  (ADR 0006).
- The controllers may write a third tag, `foundry:idle-since`. The deploy role
  may grant EventBridge a call to the prod controller. IAM can't make that
  grant name the rule, so the plan test checks that it does
  ([ADR 0007](0007-deploy-from-github-actions.md)).
- The dev controller never runs the check.
