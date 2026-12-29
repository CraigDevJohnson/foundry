---
status: accepted
date: 2026-12-28
---

# Export the open world's party at shutdown

A group should see its party in The Lobby between sessions, even when the
host is off. The GM already keeps the roster and portraits in Foundry.
[The Lobby #463](https://github.com/CraigDevJohnson/the-lobby/issues/463)
records the choice of source. [Foundry #115](https://github.com/CraigDevJohnson/foundry/issues/115)
covers the backend. The site owns the page and its access rules.

## When to publish

The host remembers the open world from its local status just before stopping
Foundry. The shared shutdown script waits for a clean stop, no writers, a
closed listener and a successful flush. Only then can it export that world.
There is no export if the world is unknown or closed. A missing Party sheet
or an empty one publishes an empty party, so removing the last member works.

[The host check](https://github.com/CraigDevJohnson/foundry/issues/114#issuecomment-8159573787)
read both a running copy and a stopped copy. A single successful read while
nobody was playing gives no assurance that a copy spans consistent writes
during a game. At shutdown the files are stable. Opening only a private
copy also keeps LevelDB's lock and recovery writes away from the live world.
A browser module would depend on a GM's browser. A separate roster on the
site would require people to maintain it twice.

A session can leave the page one session behind. If publication fails, the
last successful party stays available, possibly for longer. The export has
a 30-second budget. Its failure never changes the result of a stop, the
shutdown checks, or the decision to power off. A blocked shutdown still
leaves the host running.

## What crosses the boundary

- Keep Party sheet order for up to 12 characters. Show a name, a portrait
  when available, and a single line with level, ancestry and class when all
  three are present. Each character has up to four companions with only a
  name and an optional portrait. A companion on the sheet appears once.
- The world folder ID selects the export. Number characters and companions
  within each export. Keep actor IDs, user IDs, ownership, player names,
  world titles, file names and raw status out of the manifest and object
  keys. Never log party contents.
- The host check found no supported image tool. The private export contains
  the original portrait bytes. The controller makes the small copy on first
  read and caches only a new 384 by 384 JPEG, at most 100,000 bytes, with
  no metadata. The site never receives the original.
- Both controllers read the same exports. Each verifies its own site's
  role. The Lobby checks which Members may see the party. There is no
  second membership list in Foundry.

## How a reader gets one complete export

The host writes a private file with portraits in roster order, followed
by a 64 KiB JSON footer. The footer contains the public manifest and the
lengths of the included pictures. The host closes the file before upload.
A pipe could end early and turn an interrupted export into a short but
successful upload.

One object at `exports/current/<world>` holds one complete generation.
The export ID changes on every publication. S3 replaces the prior object
when the upload completes. No pointer can refer to missing pictures, and a
write-only host needs no ledger of old keys after a rebuild. Separate
objects and a pointer would need a way to find old keys and to distinguish
unpublished originals from current ones during cleanup.

A failed upload before completion leaves the previous object intact. If
the response is lost after completion, the host cannot know which complete
generation is current. It reports an unconfirmed result and never deletes
the current key to undo it. S3 cleans up unfinished multipart uploads after
seven days. Only the regenerable JPEGs expire.

The controller reads the footer by range and checks the lengths against
the object's size. It reads at most one original, conditional on the same
S3 entity tag. Cache keys include the export ID. The controller checks the
current export before lookup and checks that it has not changed before
returning a picture. Replacing a party retires its old portrait URLs even
if the cache still holds the bytes.

See the [API](../status-api.md#party-reads), [operations](../operations.md#party-exports)
and [bucket permissions](../../infra/README.md#party-storage).
