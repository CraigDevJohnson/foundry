'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const zlib = require('node:zlib');
const { ClassicLevel } = require('classic-level');

const {
  MAX_MEMBERS,
  MAX_PORTRAIT_BYTES,
  PartyExtractError,
  extractParty,
} = require('../../infra/templates/foundry-party.cjs');

const CLASSIC_LEVEL_PATH = path.dirname(require.resolve('classic-level/package.json'));

function pngChunk(type, data) {
  const typeBuf = Buffer.from(type, 'ascii');
  const lenBuf = Buffer.alloc(4);
  lenBuf.writeUInt32BE(data.length, 0);
  const crcInput = Buffer.concat([typeBuf, data]);
  const crcBuf = Buffer.alloc(4);
  crcBuf.writeUInt32BE(zlib.crc32(crcInput), 0);
  return Buffer.concat([lenBuf, typeBuf, data, crcBuf]);
}

function drawPng(width, height, rgba) {
  const sig = Buffer.from([0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A]);
  const ihdr = Buffer.alloc(13);
  ihdr.writeUInt32BE(width, 0);
  ihdr.writeUInt32BE(height, 4);
  ihdr[8] = 8; // bit depth
  ihdr[9] = 6; // RGBA

  const stride = 1 + width * 4;
  const raw = Buffer.alloc(stride * height);
  for (let y = 0; y < height; y++) {
    const row = y * stride;
    raw.fill(Buffer.from(rgba), row + 1, row + stride);
  }
  const idat = zlib.deflateSync(raw);
  return Buffer.concat([
    sig,
    pngChunk('IHDR', ihdr),
    pngChunk('IDAT', idat),
    pngChunk('IEND', Buffer.alloc(0)),
  ]);
}

// Valid 1x1 baseline JPEG (SOI, DQT, SOF0, DHT, SOS, entropy, EOI).
function drawJpeg() {
  return Buffer.from(
    '/9j/2wBDAAEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQH/' +
    'wAALCAABAAEBAREA/8QAFAABAAAAAAAAAAAAAAAAAAAACf/EABQQAQAAAAAAAAAAAAAAAAAAAAD/' +
    '2gAIAQEAAD8AVN//2Q==',
    'base64',
  );
}

// Valid 1x1 lossless WebP (RIFF/WEBP/VP8L).
function drawWebp() {
  return Buffer.from(
    'UklGRh4AAABXRUJQVlA4TBEAAAAvAAAAAAfQ//73v/+BiOh/AAA=',
    'base64',
  );
}

async function createWorld(t, world, entries) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'foundry-party-test-'));
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));
  const dataRoot = path.join(root, 'Data');
  const tempDir = path.join(root, 'tmp');
  const actorsDir = path.join(dataRoot, 'worlds', world, 'data', 'actors');
  fs.mkdirSync(actorsDir, { recursive: true });
  fs.mkdirSync(tempDir, { recursive: true });

  if (entries !== null) {
    const db = new ClassicLevel(actorsDir, { keyEncoding: 'utf8', valueEncoding: 'utf8' });
    await db.open();
    try {
      for (const [key, value] of entries) {
        await db.put(key, typeof value === 'string' ? value : JSON.stringify(value));
      }
    } finally {
      await db.close();
    }
  }
  const options = { world, dataRoot, tempDir, classicLevelPath: CLASSIC_LEVEL_PATH };
  return { root, dataRoot, tempDir, actorsDir, read: (overrides = {}) => extractParty({ ...options, ...overrides }) };
}

function writeFile(baseDir, relPath, content) {
  const full = path.join(baseDir, relPath);
  fs.mkdirSync(path.dirname(full), { recursive: true });
  fs.writeFileSync(full, content);
  return full;
}

function actorEntry(id, doc) {
  return [`!actors!${id}`, { _id: id, ...doc }];
}

function itemEntry(actorId, itemId, doc) {
  return [`!actors.items!${actorId}.${itemId}`, { _id: itemId, ...doc }];
}

function assertExactKeys(obj, expectedKeys) {
  assert.deepEqual(Object.keys(obj).sort(), [...expectedKeys].sort());
}

test('extracts #114-shaped world with party order, embedded items, eidolon/familiar companions, privacy, and streamed portraits', async (t) => {
  const pngBytes = drawPng(8, 8, [180, 40, 40, 255]);
  const jpegBytes = drawJpeg();
  const webpBytes = drawWebp();
  const compPngBytes = drawPng(4, 4, [20, 120, 200, 255]);

  const world = 'daybreak-demo';
  const entries = [
    actorEntry('party001', {
      type: 'party',
      name: 'Secret Campaign Title Party',
      ownership: { default: 3, userSecret99: 3 },
      system: {
        details: {
          members: [
            { uuid: 'Actor.pcSummoner' },
            { uuid: 'Actor.pcEidolon' },
            { uuid: 'Actor.pcCleric' },
            { uuid: 'Actor.pcRogue' },
            { uuid: 'Actor.npc001' },
            { uuid: 'Actor.hazard001' },
            { uuid: 'Actor.loot001' },
          ],
        },
      },
    }),
    actorEntry('pcSummoner', {
      type: 'character',
      name: '  Aeloria  \r\n \u0000Vale  ',
      img: 'worlds/daybreak-demo/portraits/Aeloria%20Vale.png',
      ownership: { default: 0, playerAlice: 3 },
      system: { details: { level: { value: 7 } } },
      flags: { 'pf2e-eidolon-helper': { eidolon: 'Actor.pcEidolon' } },
      items: ['anc1', 'cls1'],
    }),
    itemEntry('pcSummoner', 'anc1', { type: 'ancestry', name: 'Elf' }),
    itemEntry('pcSummoner', 'cls1', { type: 'class', name: 'Summoner' }),

    actorEntry('pcEidolon', {
      type: 'character',
      name: 'Cinderwing',
      img: 'assets/tokens/cinder.webp',
      ownership: { default: 0, playerAlice: 3 },
      system: { details: { level: { value: 7 } } },
      flags: { 'pf2e-eidolon-helper': { summoner: 'pcSummoner' } },
      items: ['anc2', 'cls2'],
    }),
    itemEntry('pcEidolon', 'anc2', { type: 'ancestry', name: 'Dragon' }),
    itemEntry('pcEidolon', 'cls2', { type: 'class', name: 'Eidolon' }),

    actorEntry('famOffSheet', {
      type: 'familiar',
      name: 'Pebble',
      img: 'assets/familiars/pebble.png',
      system: { master: { id: 'pcSummoner' } },
    }),

    actorEntry('pcCleric', {
      type: 'character',
      name: 'Brindle\r\n\x00 Oakhollow\x7f',
      img: 'assets/portraits/brindle.jpg',
      ownership: { default: 0, playerBob: 3 },
      system: { details: { level: { value: 5 } } },
      items: ['anc3', 'cls3', 'feat1'],
    }),
    itemEntry('pcCleric', 'anc3', { type: 'ancestry', name: 'Dwarf' }),
    itemEntry('pcCleric', 'cls3', { type: 'class', name: 'Cleric' }),
    itemEntry('pcCleric', 'feat1', { type: 'feat', name: 'Domain Initiate' }),

    actorEntry('pcRogue', {
      type: 'character',
      name: 'Vex',
      items: [{ type: 'class', name: 'Wizard' }, { type: 'ancestry', name: 'Human' }],
      img: 'modules/pf2e-tokens/vex.webp',
      system: { details: { level: { value: 6 } } },
    }),

    actorEntry('npc001', {
      type: 'npc',
      name: 'Innkeeper',
      img: 'assets/portraits/brindle.jpg',
      items: ['origItem1'],
    }),
    itemEntry('npc001', 'origItem1', {
      type: 'effect',
      name: 'Blessed',
      system: { context: { origin: { actor: 'Actor.pcCleric' } } },
    }),
    actorEntry('hazard001', { type: 'hazard', name: 'Pit Trap' }),
    actorEntry('loot001', { type: 'loot', name: 'Treasure Chest' }),
    actorEntry('offSheetChar', {
      type: 'character',
      name: 'Retired Hero',
      system: { details: { level: { value: 9 } } },
    }),
    actorEntry('offSheetFam', {
      type: 'familiar',
      name: 'Stray Owl',
      system: { master: { id: 'offSheetChar' } },
    }),
  ];

  const { dataRoot, tempDir } = await createWorld(t, world, entries);
  writeFile(dataRoot, 'worlds/daybreak-demo/portraits/Aeloria Vale.png', pngBytes);
  writeFile(dataRoot, 'assets/tokens/cinder.webp', webpBytes);
  writeFile(dataRoot, 'assets/familiars/pebble.png', compPngBytes);
  writeFile(dataRoot, 'assets/portraits/brindle.jpg', jpegBytes);
  writeFile(dataRoot, 'modules/pf2e-tokens/vex.webp', webpBytes);

  const streamed = [];
  const members = await extractParty({
    world,
    dataRoot,
    tempDir,
    classicLevelPath: CLASSIC_LEVEL_PATH,
    onPortrait(portrait) {
      assertExactKeys(portrait, ['id', 'format', 'contentType', 'bytes']);
      streamed.push({
        id: portrait.id,
        format: portrait.format,
        contentType: portrait.contentType,
        bytes: Buffer.from(portrait.bytes),
      });
    },
  });

  assert.deepEqual(members, [
    {
      id: 'm1',
      name: 'Aeloria Vale',
      summary: 'Level 7 elf summoner',
      portrait: true,
      companions: [
        { id: 'm1c1', name: 'Cinderwing', portrait: true },
        { id: 'm1c2', name: 'Pebble', portrait: true },
      ],
    },
    {
      id: 'm2',
      name: 'Brindle Oakhollow',
      summary: 'Level 5 dwarf cleric',
      portrait: true,
      companions: [],
    },
    {
      id: 'm3',
      name: 'Vex',
      portrait: false,
      companions: [],
    },
  ]);

  assertExactKeys(members[0], ['id', 'name', 'summary', 'portrait', 'companions']);
  assertExactKeys(members[0].companions[0], ['id', 'name', 'portrait']);
  assertExactKeys(members[2], ['id', 'name', 'portrait', 'companions']);
  const serialized = JSON.stringify(members);
  for (const forbidden of [
    'pcSummoner', 'pcEidolon', 'pcCleric', 'pcRogue', 'famOffSheet', 'party001',
    'playerAlice', 'playerBob', 'userSecret99', 'Secret Campaign Title',
    'Aeloria%20Vale.png', 'brindle.jpg', 'cinder.webp', 'Innkeeper', 'Retired Hero',
  ]) {
    assert.equal(serialized.includes(forbidden), false, `leaked ${forbidden}`);
  }

  assert.deepEqual(
    streamed.map((p) => ({ id: p.id, format: p.format, contentType: p.contentType })),
    [
      { id: 'm1', format: 'png', contentType: 'image/png' },
      { id: 'm1c1', format: 'webp', contentType: 'image/webp' },
      { id: 'm1c2', format: 'png', contentType: 'image/png' },
      { id: 'm2', format: 'jpeg', contentType: 'image/jpeg' },
    ],
  );
  assert.deepEqual(streamed[0].bytes, pngBytes);
  assert.deepEqual(streamed[1].bytes, webpBytes);
  assert.deepEqual(streamed[2].bytes, compPngBytes);
  assert.deepEqual(streamed[3].bytes, jpegBytes);

  assert.equal(fs.existsSync(tempDir), true);
  assert.deepEqual(fs.readdirSync(tempDir), []);
});

test('never opens or writes the live LevelDB folder even when read-only or locked', async (t) => {
  const world = 'readonly-live';
  const { dataRoot, tempDir, actorsDir } = await createWorld(t, world, [
    actorEntry('p1', {
      type: 'party',
      name: 'Party',
      system: { details: { members: [{ uuid: 'Actor.a1' }] } },
    }),
    actorEntry('a1', {
      type: 'character',
      name: 'Kael',
      system: { details: { level: { value: 3 } } },
    }),
    itemEntry('a1', 'i1', { type: 'ancestry', name: 'Human' }),
    itemEntry('a1', 'i2', { type: 'class', name: 'Fighter' }),
  ]);

  // First prove opening works while a separate ClassicLevel holds the live LOCK.
  const liveDb = new ClassicLevel(actorsDir, { keyEncoding: 'utf8', valueEncoding: 'utf8' });
  await liveDb.open();
  t.after(async () => {
    try { await liveDb.close(); } catch {}
  });
  const whileLocked = await extractParty({
    world,
    dataRoot,
    tempDir,
    classicLevelPath: CLASSIC_LEVEL_PATH,
  });
  assert.equal(whileLocked.length, 1);
  assert.equal(whileLocked[0].name, 'Kael');
  assert.equal(whileLocked[0].summary, 'Level 3 human fighter');
  await liveDb.close();

  // Next lock down live actorsDir to read-only so any direct LevelDB open would fail with EACCES.
  const liveFiles = fs.readdirSync(actorsDir);
  for (const name of liveFiles) {
    fs.chmodSync(path.join(actorsDir, name), 0o444);
  }
  fs.chmodSync(actorsDir, 0o555);
  try {
    const beforeEntries = fs.readdirSync(actorsDir).sort();
    const members = await extractParty({
      world,
      dataRoot,
      tempDir,
      classicLevelPath: CLASSIC_LEVEL_PATH,
    });
    assert.equal(members.length, 1);
    assert.deepEqual(fs.readdirSync(actorsDir).sort(), beforeEntries);
    assert.deepEqual(fs.readdirSync(tempDir), []);
  } finally {
    fs.chmodSync(actorsDir, 0o755);
    for (const name of liveFiles) {
      fs.chmodSync(path.join(actorsDir, name), 0o644);
    }
  }
});

const sheet = members => actorEntry('sheet', { type: 'party', system: { details: { members } } });

test('no Party sheet and an empty sheet both replace the old party with an empty one', async t => {
  for (const rows of [[actorEntry('solo', { type: 'character', name: 'Solo' })], [sheet([])]]) {
    const world = await createWorld(t, 'empty', rows);
    assert.deepEqual(await world.read({ onPortrait: () => assert.fail('unexpected portrait') }), []);
  }
});

test('rejects ambiguous or unreadable snapshots without leaking paths or leaving a copy', async t => {
  const bad = async (world, code, overrides = {}) => {
    await assert.rejects(() => world.read(overrides), err =>
      err instanceof PartyExtractError && err.code === code && err.message === code);
    assert.deepEqual(fs.readdirSync(world.tempDir), []);
  };
  const multiple = await createWorld(t, 'demo', [sheet([]), actorEntry('another', { type: 'party', system: { details: { members: [] } } })]);
  await bad(multiple, 'ambiguous_party');
  for (const members of [undefined, null, {}, ['Actor.a1'], [{ id: 'a1' }], [{ uuid: 'Compendium.pf2e.test.Actor.a1' }]]) {
    await bad(await createWorld(t, 'demo', [sheet(members)]), 'invalid_party_members');
  }
  for (const rows of [null, [['!actors!a1', '{not valid json']], [['!renamed!a1', { type: 'party' }]],
    [['!actors!a1', { _id: 'other' }]], [['!actors.items!malformed', {}]]]) {
    await bad(await createWorld(t, 'demo', rows), 'unreadable_actors_db');
  }

  const fixture = await createWorld(t, 'demo', [sheet([])]);
  const link = path.join(fixture.actorsDir, 'extra');
  fs.symlinkSync(writeFile(fixture.root, 'outside.txt', 'private'), link);
  await bad(fixture, 'unreadable_actors_db');
  fs.unlinkSync(link);
  fs.mkdirSync(link);
  await bad(fixture, 'unreadable_actors_db');
  fs.rmdirSync(link);

  const alias = path.join(fixture.dataRoot, 'worlds', 'alias', 'data');
  fs.mkdirSync(alias, { recursive: true });
  fs.symlinkSync(fixture.actorsDir, path.join(alias, 'actors'));
  await bad(fixture, 'unreadable_actors_db', { world: 'alias' });
  await bad(fixture, 'missing_actors_db', { world: 'missing' });
  for (const world of ['', 'Bad-World', '-leading', 'a'.repeat(65), '../escape', 'has_underscore', 'has space']) {
    await bad(fixture, 'invalid_world', { world });
  }
  const tempDir = path.join(fixture.root, 'tmp-link');
  fs.symlinkSync(fixture.tempDir, tempDir);
  await bad(fixture, 'invalid_temp_dir', { tempDir });
  await bad(fixture, 'invalid_temp_dir', { tempDir: fixture.actorsDir });
});

test('resolves one-sided eidolon links and familiar owners without creating cycles or duplicate members', async t => {
  const ids = ['shade', 'lyra', 'orin', 'spark', 'talia', 'bramble', 'cycA', 'cycB', 'self', 'moss', 'missing', 'lyra'];
  const character = (id, helper = {}) => actorEntry(id, {
    type: 'character', name: id, flags: { 'pf2e-eidolon-helper': helper },
  });
  const familiar = (id, master, name = id) => actorEntry(id, { type: 'familiar', name, system: { master: { id: master } } });
  const fixture = await createWorld(t, 'demo', [
    sheet(ids.map(id => ({ uuid: 'Actor.' + id }))),
    character('shade', { summoner: 'Actor.lyra' }), character('lyra', { eidolon: 'shade' }),
    character('orin', { eidolon: 'spark' }), character('spark'),
    character('talia'), character('bramble', { summoner: 'Actor.talia' }),
    character('cycA', { summoner: 'cycB' }), character('cycB', { summoner: 'cycA' }),
    character('self', { summoner: 'self', eidolon: 'self' }),
    familiar('moss', 'lyra'), familiar('nested', 'shade'), familiar('orphan', 42), familiar('blank', 'lyra', '  '),
  ]);
  const members = await fixture.read();
  assert.deepEqual(members.map(m => [m.name, m.companions.map(c => c.name)]), [
    ['lyra', ['shade', 'moss']], ['orin', ['spark']], ['talia', ['bramble']], ['cycA', []], ['cycB', []], ['self', []],
  ]);
});

test('enforces limits (12 members, 4 companions, 80-char text) and summary rules', async (t) => {
  const world = 'limits-world';
  const partyMembers = [];
  const entries = [];

  // Put an eidolon early on the sheet so it does not consume one of the 12 member slots.
  partyMembers.push({ uuid: 'Actor.eid01' });
  entries.push(actorEntry('eid01', {
    type: 'character',
    name: 'SheetCompanion',
    flags: { 'pf2e-eidolon-helper': { summoner: 'mem01' } },
  }));

  // Empty-name member must be left out and not consume a slot.
  partyMembers.push({ uuid: 'Actor.blankMem' });
  entries.push(actorEntry('blankMem', { type: 'character', name: ' \r\n\x00 ' }));

  for (let i = 1; i <= 15; i++) {
    const id = `mem${String(i).padStart(2, '0')}`;
    partyMembers.push({ uuid: `Actor.${id}` });
    entries.push(actorEntry(id, {
      type: 'character',
      name: i === 1 ? '😀'.repeat(85) : i === 2 ? 'A'.repeat(79) + ' BCDE' : `Hero ${i}`,
      system: {
        details: {
          level: {
            value: i === 1 ? 0 : i === 2 ? 12 : i === 3 ? '5' : i === 4 ? 4.5 : i === 5 ? -1 : 3,
          },
        },
      },
    }));
    if (i === 1) {
      entries.push(itemEntry(id, 'a', { type: 'ancestry', name: 'Gnome' }));
      entries.push(itemEntry(id, 'c', { type: 'class', name: 'Bard' }));
    } else if (i === 2) {
      entries.push(itemEntry(id, 'a', { type: 'ancestry', name: 'VeryLongAncestry'.repeat(3) }));
      entries.push(itemEntry(id, 'c', { type: 'class', name: 'VeryLongClass'.repeat(3) }));
    } else if (i === 3 || i === 4 || i === 5) {
      // Invalid level types: summary must be omitted.
      entries.push(itemEntry(id, 'a', { type: 'ancestry', name: 'Elf' }));
      entries.push(itemEntry(id, 'c', { type: 'class', name: 'Wizard' }));
    } else if (i === 6) {
      // Duplicate ancestry items: ambiguous, omit summary.
      entries.push(itemEntry(id, 'a1', { type: 'ancestry', name: 'Elf' }));
      entries.push(itemEntry(id, 'a2', { type: 'ancestry', name: 'Dwarf' }));
      entries.push(itemEntry(id, 'c1', { type: 'class', name: 'Monk' }));
    } else if (i === 7) {
      // Missing class: omit summary.
      entries.push(itemEntry(id, 'a1', { type: 'ancestry', name: 'Orc' }));
    }
  }

  // 5 off-sheet familiars + 1 on-sheet eidolon = 6 companions for mem01 -> capped at 4.
  for (const name of ['Zephyr', 'Alpha', 'Delta', 'Beta', 'Gamma']) {
    entries.push(actorEntry(`fam_${name}`, {
      type: 'familiar',
      name,
      system: { master: { id: 'mem01' } },
    }));
  }

  entries.push(actorEntry('p1', {
    type: 'party',
    name: 'Party',
    system: { details: { members: partyMembers } },
  }));

  const { dataRoot, tempDir } = await createWorld(t, world, entries);
  const members = await extractParty({
    world,
    dataRoot,
    tempDir,
    classicLevelPath: CLASSIC_LEVEL_PATH,
  });

  assert.equal(members.length, 12);
  assert.equal(members[0].id, 'm1');
  assert.equal(Array.from(members[0].name).length, 80);
  assert.equal(members[0].name, '😀'.repeat(80));
  assert.equal(members[0].summary, 'Level 0 gnome bard');
  assert.equal(members[0].companions.length, 4);
  assert.deepEqual(
    members[0].companions.map((c) => ({ id: c.id, name: c.name })),
    [
      { id: 'm1c1', name: 'SheetCompanion' }, // On-sheet companion first
      { id: 'm1c2', name: 'Alpha' },
      { id: 'm1c3', name: 'Beta' },
      { id: 'm1c4', name: 'Delta' },
    ],
  );

  // Member 2: name truncated cleanly without trailing space; summary truncated to 80 chars.
  assert.equal(members[1].name, 'A'.repeat(79));
  assert.equal(Array.from(members[1].summary).length, 80);
  assert.ok(members[1].summary.startsWith('Level 12 verylongancestry'));

  // Members 3..7: bad level, ambiguous items, or missing class -> no summary key.
  for (let idx = 2; idx <= 6; idx++) {
    assert.equal('summary' in members[idx], false, `member ${idx + 1} should have no summary`);
  }
  assert.equal(members[11].id, 'm12');
  assert.equal(members[11].name, 'Hero 12');
});

test('enforces portrait path, symlink, format, and 12 MB size boundaries', async (t) => {
  const world = 'portrait-guards';
  const validPng = drawPng(2, 2, [10, 200, 30, 255]);

  const cases = [
    ['validUrlEncoded', 'worlds/portrait-guards/Hero%20%281%29.png', true],
    ['validInternalSymlink', 'worlds/portrait-guards/internal-link.png', true],
    ['validExact12MB', 'worlds/portrait-guards/exact-12mb.png', true],
    ['over12MB', 'worlds/portrait-guards/over-12mb.png', false],
    ['webHttps', 'https://example.com/a.png', false],
    ['webHttp', 'http://example.com/a.png', false],
    ['protocolRelative', '//example.com/a.png', false],
    ['dataUri', 'data:image/png;base64,iVBORw0KGgo=', false],
    ['absolutePath', '/etc/passwd', false],
    ['coreIcon', 'icons/default.png', false],
    ['systemFolder', 'systems/pf2e/icons/hero.png', false],
    ['moduleFolder', 'modules/my-mod/hero.png', false],
    ['moduleFolderUpper', 'Modules/my-mod/hero.png', false],
    ['traversalRaw', 'worlds/portrait-guards/../../outside.png', false],
    ['traversalEncoded', 'worlds/portrait-guards/%2e%2e/%2e%2e/outside.png', false],
    ['encodedSlash', 'worlds/portrait-guards/a%2fb.png', false],
    ['encodedBackslash', 'worlds/portrait-guards/a%5cb.png', false],
    ['encodedNull', 'worlds/portrait-guards/a%00.png', false],
    ['badPercent', 'worlds/portrait-guards/%ZZ.png', false],
    ['queryString', 'worlds/portrait-guards/real.png?v=1', false],
    ['escapeSymlink', 'worlds/portrait-guards/escape-link.png', false],
    ['moduleSymlink', 'worlds/portrait-guards/module-link.png', false],
    ['systemSymlink', 'worlds/portrait-guards/system-link.png', false],
    ['missingFile', 'worlds/portrait-guards/missing.png', false],
    ['directoryPath', 'worlds/portrait-guards/subdir', false],
    ['svgDisguisedAsPng', 'worlds/portrait-guards/fake-svg.png', false],
    ['gifDisguisedAsPng', 'worlds/portrait-guards/fake-gif.png', false],
    ['emptyFile', 'worlds/portrait-guards/empty.png', false],
  ];

  // Test in chunks of <= 12 members so every case is evaluated.
  for (let start = 0; start < cases.length; start += MAX_MEMBERS) {
    const slice = cases.slice(start, start + MAX_MEMBERS);
    const partyMembers = slice.map(([id]) => ({ uuid: `Actor.${id}` }));
    const entries = [
      actorEntry('p1', { type: 'party', name: 'Party', system: { details: { members: partyMembers } } }),
      ...slice.map(([id, img]) => actorEntry(id, { type: 'character', name: id, img })),
    ];

    const { root, dataRoot, tempDir } = await createWorld(t, world, entries);
    const outsidePng = writeFile(root, 'outside.png', validPng);
    writeFile(dataRoot, 'icons/default.png', validPng);
    const realInside = writeFile(dataRoot, 'assets/real.png', validPng);
    writeFile(dataRoot, 'worlds/portrait-guards/Hero (1).png', validPng);
    writeFile(dataRoot, 'worlds/portrait-guards/real.png', validPng);
    const modPng = writeFile(dataRoot, 'modules/my-mod/hero.png', validPng);
    const sysPng = writeFile(dataRoot, 'systems/pf2e/icons/hero.png', validPng);
    fs.mkdirSync(path.join(dataRoot, 'worlds/portrait-guards/subdir'), { recursive: true });
    writeFile(dataRoot, 'worlds/portrait-guards/fake-svg.png', '<svg xmlns="http://www.w3.org/2000/svg"/>');
    writeFile(dataRoot, 'worlds/portrait-guards/fake-gif.png', 'GIF89a\x01\x00\x01\x00');
    writeFile(dataRoot, 'worlds/portrait-guards/empty.png', Buffer.alloc(0));

    if (slice.some(([id]) => id === 'validExact12MB')) {
      const exact12 = Buffer.alloc(MAX_PORTRAIT_BYTES);
      validPng.copy(exact12);
      writeFile(dataRoot, 'worlds/portrait-guards/exact-12mb.png', exact12);
    }
    if (slice.some(([id]) => id === 'over12MB')) {
      const over12 = Buffer.alloc(MAX_PORTRAIT_BYTES + 1);
      validPng.copy(over12);
      writeFile(dataRoot, 'worlds/portrait-guards/over-12mb.png', over12);
    }

    fs.symlinkSync(realInside, path.join(dataRoot, 'worlds/portrait-guards/internal-link.png'));
    fs.symlinkSync(outsidePng, path.join(dataRoot, 'worlds/portrait-guards/escape-link.png'));
    fs.symlinkSync(modPng, path.join(dataRoot, 'worlds/portrait-guards/module-link.png'));
    fs.symlinkSync(sysPng, path.join(dataRoot, 'worlds/portrait-guards/system-link.png'));

    const streamedIds = [];
    const members = await extractParty({
      world,
      dataRoot,
      tempDir,
      classicLevelPath: CLASSIC_LEVEL_PATH,
      onPortrait(p) { streamedIds.push(p.id); },
    });

    assert.equal(members.length, slice.length);
    const expectedStreamed = [];
    for (let i = 0; i < slice.length; i++) {
      const [label, , expectedPortrait] = slice[i];
      assert.equal(members[i].portrait, expectedPortrait, `case ${label}`);
      if (expectedPortrait) expectedStreamed.push(members[i].id);
    }
    assert.deepEqual(streamedIds, expectedStreamed);
  }
});

test('streams portraits synchronously and stops immediately on callback error or async callback', async (t) => {
  const world = 'stream-test';
  const validPng = drawPng(2, 2, [0, 0, 255, 255]);
  const { dataRoot, tempDir } = await createWorld(t, world, [
    actorEntry('p1', {
      type: 'party',
      name: 'Party',
      system: { details: { members: [{ uuid: 'Actor.a1' }, { uuid: 'Actor.a2' }] } },
    }),
    actorEntry('a1', { type: 'character', name: 'One', img: 'assets/one.png' }),
    actorEntry('a2', { type: 'character', name: 'Two', img: 'assets/two.png' }),
  ]);
  writeFile(dataRoot, 'assets/one.png', validPng);
  writeFile(dataRoot, 'assets/two.png', validPng);

  // Reject async callback so portraits cannot overlap in memory.
  await assert.rejects(
    () => extractParty({
      world,
      dataRoot,
      tempDir,
      classicLevelPath: CLASSIC_LEVEL_PATH,
      async onPortrait() {},
    }),
    (err) => err instanceof PartyExtractError && err.code === 'invalid_options',
  );

  // Synchronous failure on first portrait aborts before reading second portrait.
  const seen = [];
  await assert.rejects(
    () => extractParty({
      world,
      dataRoot,
      tempDir,
      classicLevelPath: CLASSIC_LEVEL_PATH,
      onPortrait(p) {
        seen.push(p.id);
        throw new Error('sink full');
      },
    }),
    /sink full/,
  );
  assert.deepEqual(seen, ['m1']);
  assert.deepEqual(fs.readdirSync(tempDir), []);
});
