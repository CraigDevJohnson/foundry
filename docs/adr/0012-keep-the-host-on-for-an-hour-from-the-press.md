---
status: accepted
date: 2026-12-27
---

# Keep the host on for another hour

When players were late or the group took a long break, somebody had to join
the world to put off the [idle stop](0009-stop-a-forgotten-host-after-an-idle-hour.md).
Craig chose to let an admin restart the hour from The Lobby with one press
([the-lobby #354](https://github.com/CraigDevJohnson/the-lobby/issues/354)).

The site's role sends [`POST /server/keep-on`](../status-api.md#post-serverkeep-on).
The controller checks the host once. If admin status would show a stop time
for that observation, the controller writes the request time to
`foundry:idle-since`. A deadline that just passed still qualifies. Both
controllers already have permission to write that tag on the same host.

The hour starts at the press. Nobody chooses an end time or turns off the
idle check. We set no cap because each further hour requires someone to
press again. If the group forgets the host, it still stops after
an idle hour. The `foundry-host-running-long` alarm still emails after
12 full hours.

The scheduled check still counts from the latest of the timer, a stop
request in this run and the last connection. It can already have decided
to stop when someone presses the button. We accept that race and let the
stop proceed. An admin can start the host again.
