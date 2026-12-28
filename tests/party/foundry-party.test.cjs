'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { spawnSync } = require('node:child_process');
const { ClassicLevel } = require('classic-level');

const {
  MAX_MEMBERS,
  PartyExtractError,
  extractParty,
} = require('../../infra/templates/foundry-party.cjs');
const { drawPng, drawJpeg, drawWebp } = require('./pictures.cjs');
const { writeWorld, PICTURES, PRIVATE } = require('./world.cjs');

const CLASSIC_LEVEL_PATH = path.dirname(require.resolve('classic-level/package.json'));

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

  partyMembers.push({ uuid: 'Actor.eid01' }, { uuid: 'Actor.blankMem' });
  entries.push(actorEntry('eid01', {
    type: 'character',
    name: 'SheetCompanion',
    flags: { 'pf2e-eidolon-helper': { summoner: 'mem01' } },
  }));
  entries.push(actorEntry('blankMem', { type: 'character', name: ' \r\n\x00 ' }));

  const cases = [
    ['😀'.repeat(85), 0, ['Gnome'], 'Bard'],
    ['A'.repeat(79) + ' BCDE', 12, ['VeryLongAncestry'.repeat(3)], 'VeryLongClass'.repeat(3)],
    ['Wrong type', '5', ['Elf'], 'Wizard'],
    ['Fractional level', 4.5, ['Elf'], 'Wizard'],
    ['Negative level', -1, ['Elf'], 'Wizard'],
    ['Two ancestries', 3, ['Elf', 'Dwarf'], 'Monk'],
    ['No class', 3, ['Orc']],
  ];
  for (let i = 1; i <= 15; i++) {
    const id = 'mem' + String(i).padStart(2, '0');
    partyMembers.push({ uuid: 'Actor.' + id });
    const [name, level, ancestries, cls] = cases[i - 1] ?? ['Hero ' + i, 3, []];
    entries.push(actorEntry(id, { type: 'character', name, system: { details: { level: { value: level } } } }));
    for (const [index, ancestry] of ancestries.entries()) {
      entries.push(itemEntry(id, 'a' + index, { type: 'ancestry', name: ancestry }));
    }
    if (cls) entries.push(itemEntry(id, 'c', { type: 'class', name: cls }));
  }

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

  assert.equal(members[1].name, 'A'.repeat(79));
  assert.equal(Array.from(members[1].summary).length, 80);
  assert.ok(members[1].summary.startsWith('Level 12 verylongancestry'));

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
      const exact12 = Buffer.alloc(12_000_000);
      validPng.copy(exact12);
      writeFile(dataRoot, 'worlds/portrait-guards/exact-12mb.png', exact12);
    }
    if (slice.some(([id]) => id === 'over12MB')) {
      const over12 = Buffer.alloc(12_000_001);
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

const READER = path.join(__dirname, '../../infra/templates/foundry-party.cjs');
const FOOTER_BYTES = 65_536;

async function runReader(t, phase, change) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'foundry-party-cli-'));
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));
  const data = path.join(root, 'Data');
  await writeWorld(data, 'demo-world', phase);
  change?.(data);
  const work = path.join(root, 'work');
  fs.mkdirSync(work);
  const output = path.join(work, 'export');
  const result = spawnSync(process.execPath, [READER, 'demo-world', work, output, data, CLASSIC_LEVEL_PATH],
    { encoding: 'utf8', env: {} });
  return { result, work, output };
}

function readExport(file) {
  const blob = fs.readFileSync(file);
  const footer = blob.subarray(-FOOTER_BYTES).toString('utf8');
  assert.match(footer, /^\{.*\} +$/);
  return { blob, originals: blob.subarray(0, -FOOTER_BYTES), ...JSON.parse(footer) };
}

test('the command writes the originals in order, then the fixed-size footer', async (t) => {
  const { result, work, output } = await runReader(t, 'full');
  assert.deepEqual([result.status, result.stdout, result.stderr], [0, 'members=2 companions=2 portraits=3\n', '']);
  assert.deepEqual(fs.readdirSync(work), ['export']);
  assert.equal(fs.statSync(output).mode & 0o777, 0o600);

  const { blob, originals, manifest, lengths, ...rest } = readExport(output);
  assert.deepEqual(rest, {});
  assertExactKeys(manifest, ['export', 'exported_at', 'members']);
  assert.match(manifest.export, /^[a-z0-9-]{1,40}$/);
  assert.match(manifest.exported_at, /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ$/);
  assert.ok(Math.abs(Date.parse(manifest.exported_at) - Date.now()) < 60_000);
  assert.deepEqual(manifest.members, [
    { id: 'm1', name: 'Cyan River', portrait: true, summary: 'Level 5 dwarf cleric',
      companions: [{ id: 'm1c1', name: 'Echo', portrait: true }] },
    { id: 'm2', name: 'Test Pine', portrait: false,
      companions: [{ id: 'm2c1', name: 'Twill', portrait: true }] },
  ]);
  assert.deepEqual(lengths, [PICTURES.member, PICTURES.eidolon, PICTURES.familiar].map(p => p.length));
  assert.ok(originals.equals(Buffer.concat([PICTURES.member, PICTURES.eidolon, PICTURES.familiar])));
  for (const secret of PRIVATE) assert.ok(!blob.includes(secret), secret);

  const again = await runReader(t, 'full');
  assert.notEqual(readExport(again.output).manifest.export, manifest.export);
});

test('the command writes an empty party for an empty or missing Party sheet', async (t) => {
  for (const phase of ['empty', 'absent']) {
    const { result, output } = await runReader(t, phase);
    assert.deepEqual([result.status, result.stdout], [0, 'members=0 companions=0 portraits=0\n']);
    const { originals, manifest, lengths } = readExport(output);
    assert.deepEqual([originals.length, manifest.members, lengths], [0, [], []]);
  }
});

test('the command fails with a fixed code and no footer when the world cannot be read', async (t) => {
  const { result, work, output } = await runReader(t, 'full', data => {
    const actors = path.join(data, 'worlds/demo-world/data/actors');
    fs.writeFileSync(path.join(actors, 'CURRENT'), 'MANIFEST-privateMarker\n');
  });
  assert.deepEqual([result.status, result.stdout, result.stderr], [1, '', 'unreadable_actors_db\n']);
  assert.deepEqual(fs.readdirSync(work), ['export']);
  assert.equal(fs.statSync(output).size, 0);
});

test('the command never replaces a file or prints a system error', async (t) => {
  const { output, work } = await runReader(t, 'empty');
  const before = fs.readFileSync(output);
  const result = spawnSync(process.execPath, [READER, 'demo-world', work, output], { encoding: 'utf8', env: {} });
  assert.deepEqual([result.status, result.stdout, result.stderr], [1, '', 'export_failed\n']);
  assert.ok(fs.readFileSync(output).equals(before));
});
