# Party

The site can read the party of each world as the host last exported it: `GET /parties` names the worlds, `GET /parties/{world}` answers the characters and their companions, and `GET /parties/{world}/{export}/portraits/{id}` answers a small JPEG. The answers come from the stored export, so they are the same while the host is off. Only the controller's own site gets them. The Lobby's `/foundry` page shows them to a group.

## Sub-features

- `party-worlds` lists every world with a current export, across all pages of the listing, and none when there is no export.
- `party-read` answers the current export: its ID, its time, and each member's number, name, optional summary, whether there is a portrait, and companions.
- `party-empty` answers an export with no members as an empty list.
- `party-none` answers `404` with `{"code":"no_party"}` for a world with no export and for a world ID that breaks the rule.
- `party-portrait` answers a JPEG of 384 by 384 and at most 100,000 bytes with no metadata, cropped from the top centre of a tall picture and the centre of a wide one.
- `party-copy` keeps the small copy on the first read and serves it on the next, and makes it again when the kept one is not a clean small JPEG.
- `party-stale` answers `404` with `{"code":"no_portrait"}` for a replaced export, also when the host publishes in the middle of the read.
- `party-no-portrait` answers the same for a member without a portrait, a picture that can't be used, and a path that breaks the rules.
- `party-unavailable` answers `503` with `{"code":"unavailable"}` within 5 seconds when S3 refuses, fails, does not answer or holds a broken export.
- `party-callers` answers `404` with `{"code":"not_found"}` to every caller but the controller's own site role, on the local port too, before S3 is read.
- `party-methods` answers `HEAD` like `GET` and other methods with `405` and `Allow`.
- `party-private` puts no name, world, bucket, key or S3 error in a log line or an error answer, and never asks EC2 or Systems Manager.

## How to get to it (user POV)

- Open The Lobby's `/foundry` page. The site sends signed `GET` requests to the controller's Function URL. Drive this entry point with `control-foundry invoke`.
- An operator who runs `task run` gets `404` from these routes on the local port. Drive that refusal with `control-foundry request`.

## Driving it with control-foundry

Preconditions:

- A run is live and `control-foundry doctor` exits 0.
- `control-foundry` is on `PATH`, as [Launch](../SKILL.md#launch) shows. With several runs live, `VERIFY_FOUNDRY_RUN` names yours.
- The host stays `stopped` throughout.

Every block below runs as written, in this order. To run them all from the repository root and stop at the first one that fails:

``bash -e <(sed -n '/^```sh$/,/^```$/{/^```/d;p;}' .agents/skills/verify-foundry/features/party.md)``

- **Check before.** Nothing is published and nothing was asked. The two reads show an empty list and no party. The `expect` exits 1, and the block passes because it does.

```sh
control-foundry world reset
control-foundry invoke GET /parties --label party-worlds --expect-status 200 --expect-body '{"worlds":[]}' --expect-header 'Content-Type: application/json' --expect-header 'Cache-Control: no-store' --expect-calls ec2=0,ssm=0,ListObjectsV2=1
control-foundry invoke GET /parties/test-world --label party-none --expect-status 404 --expect-code no_party --expect-calls ec2=0,ssm=0
if control-foundry expect --label "party-portrait before" --world host=stopped,party=test-world/test-1,small-copies=1 --calls ec2=0,ssm=0,PutObject=1; then exit 1; fi
```

- **Read the party.** The host has published `test-1`. The listing names the world, and the export has two members with a portrait, one without a portrait or a summary, and a companion.

```sh
control-foundry world party export test-1
control-foundry invoke GET /parties --label party-worlds --expect-status 200 --expect-body '{"worlds":["test-world"]}' --expect-calls ec2=0,ssm=0
control-foundry invoke GET /parties/test-world --label party-read --expect-status 200 --expect-header 'Content-Type: application/json' --expect-header 'Cache-Control: no-store' --expect-body '"export":"test-1"' --expect-body '"exported_at":"20' --expect-body '{"id":"m1","name":"Brindle Oakhollow","summary":"Level 5 dwarf cleric","portrait":true,"companions":[{"id":"m1c1","name":"Pebble","portrait":true}]}' --expect-body '{"id":"m2","name":"Sella Marsh","portrait":false,"companions":[]}' --expect-body '"id":"m3"' --expect-absent lengths --expect-absent foundry-party --expect-absent exports/ --expect-calls ec2=0,ssm=0 --expect-call GetObject:Key=exports/current/test-world,Range=bytes=-65536
```

- **First portrait.** No small copy is kept yet. The controller reads the original only from the export it checked, keeps one copy, and confirms the export last. `--expect-portrait` checks the base64 encoding, the size, the signature, the dimensions, the metadata and the crop.

```sh
control-foundry invoke GET /parties/test-world/test-1/portraits/m1 --label party-portrait --expect-status 200 --expect-header 'Content-Type: image/jpeg' --expect-header 'Cache-Control: no-store' --expect-portrait red,green,blue,yellow --expect-calls ec2=0,ssm=0,GetObject=3,PutObject=1,HeadObject=1 --expect-call GetObject:Key=exports/current/test-world,IfMatch=current --expect-call PutObject:Key=exports/small/test-world/test-1/m1.jpg,ContentType=image/jpeg --expect-call HeadObject:Key=exports/current/test-world,IfMatch=current
```

- **Check after.** Repeat the first check. It exits 0.

```sh
control-foundry expect --label "party-portrait after" --world host=stopped,party=test-world/test-1,small-copies=1 --calls ec2=0,ssm=0,PutObject=1
```

- **Kept copy.** The second read serves the copy: two reads, nothing written, and the export still confirmed.

```sh
control-foundry invoke GET /parties/test-world/test-1/portraits/m1 --label party-copy --expect-status 200 --expect-portrait red,green,blue,yellow --expect-calls ec2=0,ssm=0,GetObject=2,PutObject=0,HeadObject=1 --expect-call GetObject:Key=exports/small/test-world/test-1/m1.jpg --expect-call HeadObject:Key=exports/current/test-world,IfMatch=current
```

- **Other portraits.** The companion's picture is wide and the third member's is tall. Each starts at another color, so one can't pass for another.

```sh
control-foundry invoke GET /parties/test-world/test-1/portraits/m1c1 --label party-portrait --expect-status 200 --expect-portrait green,blue,yellow,red --expect-calls PutObject=1
control-foundry invoke GET /parties/test-world/test-1/portraits/m3 --label party-portrait --expect-status 200 --expect-portrait blue,yellow,red,green --expect-calls PutObject=1
```

- **Spoiled copy.** Something else put metadata in the kept copies. The controller makes a clean one again.

```sh
control-foundry world party spoil-copies
control-foundry invoke GET /parties/test-world/test-1/portraits/m1 --label party-copy --expect-status 200 --expect-portrait red,green,blue,yellow --expect-calls GetObject=3,PutObject=1,HeadObject=1
```

- **Copy not kept.** S3 refuses the copy. The portrait is still served.

```sh
control-foundry world party spoil-copies
control-foundry world fault PutObject AccessDenied --http 403
control-foundry invoke GET /parties/test-world/test-1/portraits/m1 --label party-copy --expect-status 200 --expect-portrait red,green,blue,yellow --expect-calls PutObject=1
control-foundry world fault PutObject ok
```

- **No portrait.** Ask for a member without one, for numbers that are not in the export, and with parts that break the rules. None is a redirect.

```sh
for id in m2 m4 m1c2 m13 m1c5 m01 M1 m1.jpg m1%2Fx; do
  control-foundry invoke GET "/parties/test-world/test-1/portraits/$id" --label party-no-portrait --expect-status 404 --expect-code no_portrait --expect-calls ec2=0,ssm=0,PutObject=0
done
control-foundry invoke GET /parties/test-world/test_1/portraits/m1 --label party-no-portrait --expect-status 404 --expect-code no_portrait --expect-calls none
control-foundry invoke GET /parties/Test_World/test-1/portraits/m1 --label party-no-portrait --expect-status 404 --expect-code no_portrait --expect-calls none
control-foundry invoke GET /parties/other-world/test-1/portraits/m1 --label party-no-portrait --expect-status 404 --expect-code no_portrait --expect-calls ec2=0,ssm=0,PutObject=0
```

- **Bad world.** Ask for worlds that break the ID rule. None reaches S3.

```sh
for world in Test_World -test test%2Fworld ..%2Fserver %2e%2e "$(printf 'a%.0s' {1..65})"; do
  control-foundry invoke GET "/parties/$world" --label party-none --expect-status 404 --expect-code no_party --expect-calls none
done
```

- **Replaced export.** The host publishes `test-2`. The old address stops at once, though its small copies are still there, and the new one works.

```sh
control-foundry world party export test-2
control-foundry invoke GET /parties/test-world/test-1/portraits/m1 --label party-stale --expect-status 404 --expect-code no_portrait --expect-calls PutObject=0
control-foundry invoke GET /parties/test-world --label party-stale --expect-status 200 --expect-body '"export":"test-2"' --expect-absent test-1
control-foundry invoke GET /parties/test-world/test-2/portraits/m1 --label party-stale --expect-status 200 --expect-portrait red,green,blue,yellow --expect-calls PutObject=1
```

- **Replaced during a read.** The host publishes right after the controller reads a kept copy, and then right after it finds none. The first read ends at the last check, the second at the original.

```sh
control-foundry world party export test-3 --after GetObject:Key=exports/small/test-world/test-2/m1.jpg
control-foundry invoke GET /parties/test-world/test-2/portraits/m1 --label party-stale --expect-status 404 --expect-code no_portrait --expect-calls PutObject=0 --expect-call HeadObject:Key=exports/current/test-world,IfMatch=stale
control-foundry world party export test-4 --after GetObject:Key=exports/small/test-world/test-3/m1.jpg
control-foundry invoke GET /parties/test-world/test-3/portraits/m1 --label party-stale --expect-status 404 --expect-code no_portrait --expect-calls PutObject=0 --expect-call GetObject:Key=exports/current/test-world,IfMatch=stale
control-foundry expect --label party-stale --world party=test-world/test-4
```

- **Removed during a read.** An operator deletes the export after the controller found a kept copy.

```sh
control-foundry invoke GET /parties/test-world/test-4/portraits/m1 --label party-stale --expect-status 200 --expect-portrait red,green,blue,yellow
control-foundry world party remove --after GetObject:Key=exports/small/test-world/test-4/m1.jpg
control-foundry invoke GET /parties/test-world/test-4/portraits/m1 --label party-stale --expect-status 404 --expect-code no_portrait --expect-calls HeadObject=1,PutObject=0
control-foundry expect --label party-stale --world party=none
```

- **No export, either way S3 says it.** S3 can answer `403` or `404` for a key that is not there.

```sh
control-foundry invoke GET /parties/test-world --label party-none --expect-status 404 --expect-code no_party --expect-calls ec2=0,ssm=0
control-foundry world party missing-key 404
control-foundry invoke GET /parties/test-world --label party-none --expect-status 404 --expect-code no_party --expect-calls ec2=0,ssm=0
control-foundry world party export test-1
control-foundry invoke GET /parties/test-world/test-1/portraits/m1 --label party-portrait --expect-status 200 --expect-portrait red,green,blue,yellow
control-foundry world party missing-key 403
```

- **Empty party.** The world has no Party sheet, or an empty one.

```sh
control-foundry world party export test-5 --empty
control-foundry invoke GET /parties/test-world --label party-empty --expect-status 200 --expect-body '"export":"test-5"' --expect-body '"members":[]'
control-foundry invoke GET /parties/test-world/test-5/portraits/m1 --label party-no-portrait --expect-status 404 --expect-code no_portrait --expect-calls PutObject=0
```

- **Several worlds.** A world whose name starts like another's does not stand in for it. The third world is on the second page of the listing.

```sh
control-foundry world party remove
control-foundry world party export test-1 --world test-world-two
control-foundry invoke GET /parties/test-world --label party-none --expect-status 404 --expect-code no_party --expect-calls ec2=0,ssm=0
control-foundry world party export test-1 --world other-world
control-foundry world party export test-1
control-foundry invoke GET /parties --label party-worlds --expect-status 200 --expect-body '{"worlds":["other-world","test-world","test-world-two"]}' --expect-calls ec2=0,ssm=0,ListObjectsV2=2
```

- **Unusable picture.** The original is no picture. Nothing of it is served or kept.

```sh
control-foundry world party export test-6 --broken portrait
control-foundry invoke GET /parties/test-world/test-6/portraits/m1 --label party-no-portrait --expect-status 404 --expect-code no_portrait --expect-absent verify-foundry-private-text --expect-calls PutObject=0
```

- **Broken export.** The footer is cut short, or its lengths do not add up.

```sh
for broken in footer lengths; do
  control-foundry world party export test-7 --broken "$broken"
  control-foundry invoke GET /parties/test-world --label party-unavailable --expect-status 503 --expect-code unavailable --expect-absent verify-foundry-private-text --expect-calls ec2=0,ssm=0
  control-foundry invoke GET /parties/test-world/test-7/portraits/m1 --label party-unavailable --expect-status 503 --expect-code unavailable --expect-calls PutObject=0
done
```

- **S3 refuses.** The export is there and the read is refused, then the listing that would tell is refused too. Neither is taken for a missing party.

```sh
control-foundry world party export test-1
control-foundry world fault GetObject AccessDenied --http 403
control-foundry invoke GET /parties/test-world --label party-unavailable --expect-status 503 --expect-code unavailable --expect-absent AccessDenied --expect-absent exports/ --expect-calls ec2=0,ssm=0
control-foundry world fault ListObjectsV2 AccessDenied --http 403
control-foundry invoke GET /parties/test-world --label party-unavailable --expect-status 503 --expect-code unavailable --expect-absent AccessDenied
control-foundry invoke GET /parties --label party-unavailable --expect-status 503 --expect-code unavailable --expect-absent AccessDenied --expect-absent foundry-party
control-foundry world fault ListObjectsV2 ok
```

- **S3 fails or hangs.** An internal error, then no answer, then a failure at the last check of a kept copy.

```sh
control-foundry world fault GetObject InternalError --http 500
control-foundry invoke GET /parties/test-world --label party-unavailable --expect-status 503 --expect-code unavailable --expect-absent InternalError
control-foundry world fault GetObject hang
control-foundry invoke GET /parties/test-world/test-1/portraits/m1 --label party-unavailable --expect-status 503 --expect-code unavailable --expect-seconds 1-5
control-foundry world fault GetObject ok
control-foundry world fault HeadObject InternalError --http 500
control-foundry invoke GET /parties/test-world/test-1/portraits/m1 --label party-unavailable --expect-status 503 --expect-code unavailable --expect-calls HeadObject=2
control-foundry world fault HeadObject ok
```

- **Methods.** `HEAD` is answered and nothing else is.

```sh
for path in /parties /parties/test-world /parties/test-world/test-1/portraits/m1; do
  control-foundry invoke HEAD "$path" --label party-methods --expect-status 200 --expect-calls ec2=0,ssm=0
  control-foundry invoke DELETE "$path" --label party-methods --expect-status 405 --expect-code method_not_allowed --expect-header 'Allow: GET, HEAD' --expect-header 'Cache-Control: no-store' --expect-calls none
done
```

- **Private.** The reads above were logged, without what they read.

```sh
control-foundry expect --label party-private --world host=stopped --calls ec2=0,ssm=0 --log request:method=GET,status=200 --log request:method=GET,status=503 --never-logged test-world --never-logged test-1 --never-logged Brindle --never-logged foundry-party --never-logged exports/ --never-logged AccessDenied --never-logged InternalError --never-logged verify-foundry-private-text
```

- **Other callers.** The export is there, and only the site's own role gets it. The other site, the operator, an unsigned request, a role whose name starts like the site's and the same role name in another account do not.

```sh
control-foundry world reset
control-foundry world party export test-1
for path in /parties /parties/test-world /parties/test-world/test-1/portraits/m1; do
  for caller in other-site operator unsigned arn:aws:sts::123456789012:assumed-role/site-dev-server-two/verify-foundry arn:aws:sts::210987654321:assumed-role/site-dev-server/verify-foundry; do
    control-foundry invoke GET "$path" --caller "$caller" --member member@example.com --label party-callers --expect-status 404 --expect-code not_found --expect-header 'Cache-Control: no-store' --expect-calls none
  done
done
```

- **Local port.** It has no signed caller, so it gets the same refusal. A request addressed to another name is stopped before that.

```sh
for path in /parties /parties/test-world /parties/test-world/test-1/portraits/m1; do
  control-foundry request GET "$path" --header 'X-Lobby-Member: member@example.com' --label party-callers --expect-status 404 --expect-code not_found --expect-calls none
  control-foundry request GET "$path" --header 'Host: rebound.example:8083' --label party-callers --expect-status 421 --expect-code not_local --expect-calls none
done
control-foundry invoke GET /parties --caller site --label party-callers --expect-status 200 --expect-body '{"worlds":["test-world"]}'
```

- **S3 down, status up.** Host status does not wait for the party's bucket.

```sh
for operation in ListObjectsV2 GetObject HeadObject PutObject; do control-foundry world fault "$operation" hang; done
control-foundry invoke GET /server --label party-private --expect-status 200 --expect-state stopped --expect-calls DescribeInstances=1,s3=0 --expect-seconds 0-2
control-foundry world reset
```

- **No bucket set.** An older local setup has no `FOUNDRY_PARTY_BUCKET`. The controller still starts. It never ends by itself, so `cli` stops it after 2 seconds with exit status 124.

```sh
control-foundry cli --label party-callers --timeout 2 --expect-exit 124 --expect-stderr '"msg":"listening"' 'FOUNDRY_ADDR=127.0.0.1:0 FOUNDRY_AWS_REGION=us-west-2 FOUNDRY_INSTANCE_ID=i-0123456789abcdef0 FOUNDRY_HTTPS_URL=https://127.0.0.1:1/join "$VF_CONTROLLER"'
```

## Gotchas

- The blocks build on each other. After a failure, start again from the first one: it resets the stand-ins.
- `control-foundry world reset` empties the bucket and clears the faults.
- The host never exports here. `world party export` stands for the upload at the end of a session. The names and pictures are invented and made in memory.
- `--expect-portrait` names the colors top left, top right, bottom left and bottom right. A wrong crop or a squeezed picture shows magenta in a corner or moves the quarters.
- A step shows the size and a digest of a portrait, never its bytes. A body such as `<21034 bytes that are not text, ...>` with `isBase64Encoded false` means the function returned a JPEG as text, which a Function URL would break.
- `IfMatch` in a listed call reads `current` or `stale`, not the ETag. A read without it was not tied to one export.
- `GetObject=3` is the export's footer, the small copy that is not there, and the original. `GetObject=2` is the footer and the kept copy.
- `HeadObject=2` with an `InternalError` is one call and the SDK's one retry. A `403`, `404` or `412` is not retried.
- `hang` makes the read take about 4 seconds, the controller's own limit. The step is slow, not stuck.
- `HEAD` prepares and keeps a portrait as `GET` does.
