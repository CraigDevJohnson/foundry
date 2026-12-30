# Foundry management

The operation of Craig's hosted Foundry VTT installation and its host.

## Language

**Management plane**:
The tools through which an operator manages the hosted Foundry VTT installation
and its host.
_Avoid_: Foundry VTT (when referring to management tools)

**Controller**:
The Lambda function The Lobby calls to read the host's status and party
exports, start the host or send it the stop. One runs for
each Lobby site environment. The prod one also runs the idle check.

**Deploy run**:
A run of the Deploy workflow, which Craig starts and approves. A plan run
posts the plan and its digest; an apply run applies only a plan with the
digest Craig gives it.
_Avoid_: Release, rollout

**Foundry VTT**:
Foundry Virtual Tabletop, the application Craig hosts for tabletop play.
_Avoid_: Management plane

**Host**:
The compute environment on which the hosted Foundry VTT application runs.
_Avoid_: Foundry VTT (when referring to the machine)

<a name="operator"></a>

**Operator**:
Craig manages the hosted installation and its host.
The Lobby checks each Member's grants before calling the controller.
Members with `foundry` or `foundry-admin` can see the host's status and
the join link on `/foundry`. Only Members with `foundry-admin` can start
or stop the host on that same status card.
The controller does not check Member grants.
_Avoid_: Player (when referring to management authority)

**Player**:
A person using the hosted Foundry VTT application for tabletop play.
Playing in a game does not grant permission to manage the host.

**World ID**:
The name of a world's folder in Foundry VTT, such as `test-world`. The host
reports the open world's ID, and The Lobby maps it to a campaign name.
_Avoid_: World title (which stays on the host), world name

**Party**

The characters on one world's Party sheet and their linked companions.
A companion listed on the sheet still belongs under its character.
The party is independent of who is connected or can manage the host.

**Party export**

The last complete copy of a world's party for The Lobby. The host publishes
it after a clean shutdown and the controller can read it while the host is
off. Each export has its own ID and numbering for members and companions.
It has too little data to restore a world.

**Foundry VTT service**:
The running Foundry VTT application on the host. Restarting this service is a
separate operation from stopping and starting the host.
_Avoid_: Host restart, EC2 restart (when referring to an application restart)

**Reverse proxy**:
nginx on the host, which answers `https://foundry.craigdevjohnson.com` on
port 443 and hands each request to the Foundry VTT service on port 30000,
which only the host can reach (ADR 0008).
_Avoid_: Load balancer, Cloudflare proxy (neither is in use)

**Session**:
A period of tabletop play or solo GM preparation on the hosted Foundry VTT
installation.

**Start session**:
The action that starts the host for play or preparation.
_Avoid_: Launch world (which concerns activity inside Foundry VTT)

**End session**:
The action that shuts Foundry down cleanly and then stops the host after play
or preparation. If the shutdown fails, the host keeps running. It takes no
backup of its own: the next scheduled recovery point holds the finished
session.
_Avoid_: Power off (when Foundry has not been shut down first)

**Idle stop**:
The End session the controller runs by itself after 60 minutes with nobody
connected, or with no world open (ADR 0009). It needs no confirmation.
An admin can restart the hour from The Lobby (ADR 0012).
_Avoid_: Auto-shutdown, timeout

**Idle check**:
The controller's scheduled look at the host, every five minutes, that decides
whether an idle stop is due.
_Avoid_: Health check

**Session backup**:
A recovery copy captured during End session. None is taken: Craig dropped the
step on 2026-10-16 (issue #7), and older documents that name it describe the
earlier plan.
_Avoid_: World backup (when the copy covers the installation rather than one world)

**Scheduled recovery point**:
Data Lifecycle Manager takes snapshots of each volume whether or not Foundry
is running. It keeps 7 daily, 4 weekly and 6 monthly snapshots per volume.
The first snapshot after a session is that session's backup.

**Pre-upgrade backup**:
A recovery copy captured before an upgrade and retained until the operator
explicitly releases it.

**Restore drill**:
An isolated restoration of a recovery copy that demonstrates the hosted game
can be recovered. It is distinct from checking a backup's integrity.
_Avoid_: Integrity check (when referring to demonstrated recovery)
