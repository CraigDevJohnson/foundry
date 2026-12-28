---
status: accepted
date: 2026-12-24
---

# Name the open world in a tag of its own

The host's sampler publishes the open world's ID in a second EC2 tag,
`foundry:world`. The controller gives that ID as `checks.world` on a `ready`
host, to players and admins alike. The Lobby maps it to a campaign name, so a
player can see which game is open before joining
([#104](https://github.com/CraigDevJohnson/foundry/issues/104),
[the-lobby #389](https://github.com/CraigDevJohnson/the-lobby/issues/389)).

## The tag

The value has one of three forms:

| Value | Meaning |
| --- | --- |
| `<Unix seconds>:<id>` | Foundry answered, and this world is open |
| `<Unix seconds>:` | Foundry answered, and no world is open |
| `unknown` | The sampler can't tell |

`none` would be a valid world ID, and so would `unknown`. An ID is never empty
and always follows a time, so no ID can look like either of the other two
forms.

The sampler writes both tags in one call, so they always come from the same
read. The format of `foundry:users` does not change.

## What it may hold

An ID is 1 to 64 lowercase letters, digits and hyphens, and starts with a
letter or a digit. The sampler publishes nothing else, and the controller
checks the form again.

The ID is the name of the world's folder. Craig allowed it in
[#78](https://github.com/CraigDevJohnson/foundry/issues/78) and ruled out
player names, world titles and raw status responses. Anyone with AWS access to
the instance's tags or audit records can see the ID. No controller log line
holds it.

## Considered options

- **One more field in `foundry:users`.** Rejected. It needs no new permission,
  but controllers from before this change then ignore the last time somebody
  was connected, and the idle stop counts its hour from that time.
- **No tag when there is no ID.** Rejected. The host can't delete tags, so the
  last ID would stay. The controller would soon ignore it as stale, but nothing
  would say that no world is open.

## Consequences

- The host role may write two tags. The deploy role can't change the host role,
  so Craig applies its policy by hand, before the host gets the new sampler
  ([operations](../operations.md#connected-users)).
- A controller from before this change ignores the tag. A new controller leaves
  the field out for a host that doesn't write the tag yet.
- The idle check counts a fresh tag in the form for no open world as idle
  ([#106](https://github.com/CraigDevJohnson/foundry/issues/106)). On the live
  host the join page answered 200 with no world open, so without the tag the
  check can't tell that from an open world whose count can't be read. It ignores
  the other two forms.
- Foundry does not document its status. The sampler takes only an `active` of
  `false` as no open world. A missing field or any other value is `unknown`, so
  an update that renamed the field can't make the tag say that the host is empty
  while people play. The check then can't tell, as before #106, and the
  `foundry-idle-check-failed` alarm fires. The [live check for #106](https://github.com/CraigDevJohnson/foundry/issues/106#issuecomment-8102420276)
  confirmed the empty ID in setup and the idle stop.
- After a switch of worlds, the answer can name the earlier world for up to 30
  seconds.
- For [#108](https://github.com/CraigDevJohnson/foundry/issues/108), the
  controller also reports a fresh observation of no open world as
  `checks.no_world` on both status reads of a `ready` host. A fresh positive
  count overrides it. This keeps the six states and required join address
  that The Lobby validates. The Lobby would treat an unfamiliar state or
  missing address as a failed check and could still offer its fallback link.
