'use strict';

// Writes an invented world the way Foundry stores one, for the offline checks:
// node tests/party/world.cjs DATA_ROOT WORLD [full|empty|absent]

const fs = require('node:fs');
const path = require('node:path');
const { ClassicLevel } = require('classic-level');
const { drawPng } = require('./pictures.cjs');

const PICTURES = {
  member: drawPng(600, 900, [40, 160, 180, 255]),
  eidolon: drawPng(500, 500, [180, 80, 40, 255]),
  familiar: drawPng(900, 400, [90, 60, 170, 255]),
};

// Nothing here may reach an export, a log or a command's output.
const PRIVATE = ['privateMarker', 'PARTYxxx00000abc', 'CYANxxxx00000abc', 'ECHOxxxx00000abc', 'PINExxxx00000abc',
  'TWILLxxx00000abc', 'NPCxxxxx00000abc', 'HideThisOne', 'cyan%20river', 'cyan river'];

const actor = (id, type, name, img, extra = {}) => [
  ['!actors!' + id, { _id: id, type, name, img, ownership: { privateMarkerUser: 3 },
    system: { details: { level: { value: 5 } } }, ...extra }],
  ['!actors.items!' + id + '.ancestry00000000', { _id: 'ancestry00000000', type: 'ancestry', name: 'Dwarf' }],
  ['!actors.items!' + id + '.class00000000000', { _id: 'class00000000000', type: 'class', name: 'Cleric' }],
];

const CHARACTERS = [
  ...actor('ECHOxxxx00000abc', 'character', 'Echo', 'uploads/echo.png',
    { flags: { 'pf2e-eidolon-helper': { summoner: 'Actor.CYANxxxx00000abc' } } }),
  ...actor('CYANxxxx00000abc', 'character', ' Cyan\n  River ', 'uploads/cyan%20river.png'),
  ...actor('PINExxxx00000abc', 'character', 'Test Pine', 'icons/privateMarker.svg', { system: {} }),
  ...actor('TWILLxxx00000abc', 'familiar', 'Twill', 'uploads/twill.png',
    { system: { master: { id: 'PINExxxx00000abc' } } }),
  ...actor('NPCxxxxx00000abc', 'npc', 'HideThisOne', 'uploads/echo.png'),
];

const PARTY = '!actors!PARTYxxx00000abc';

async function writeWorld(dataRoot, world, phase = 'full') {
  const uploads = path.join(dataRoot, 'uploads');
  const actors = path.join(dataRoot, 'worlds', world, 'data', 'actors');
  fs.mkdirSync(uploads, { recursive: true });
  fs.mkdirSync(actors, { recursive: true });
  fs.writeFileSync(path.join(uploads, 'cyan river.png'), PICTURES.member);
  fs.writeFileSync(path.join(uploads, 'echo.png'), PICTURES.eidolon);
  fs.writeFileSync(path.join(uploads, 'twill.png'), PICTURES.familiar);

  const members = ['ECHOxxxx00000abc', 'CYANxxxx00000abc', 'PINExxxx00000abc', 'NPCxxxxx00000abc'];
  const party = { _id: 'PARTYxxx00000abc', type: 'party', name: 'privateMarkerParty',
    system: { details: { members: phase === 'empty' ? [] : members.map(id => ({ uuid: 'Actor.' + id })) } } };
  const db = new ClassicLevel(actors, { valueEncoding: 'json' });
  await db.open();
  try {
    await db.clear();
    for (const [key, value] of CHARACTERS) await db.put(key, value);
    if (phase !== 'absent') await db.put(PARTY, party);
  } finally {
    await db.close();
  }
}

if (require.main === module) {
  const [dataRoot, world, phase] = process.argv.slice(2);
  writeWorld(dataRoot, world, phase);
}

module.exports = { writeWorld, PICTURES, PRIVATE };
