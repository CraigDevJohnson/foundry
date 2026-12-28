'use strict';

const { randomUUID } = require('node:crypto');
const fs = require('node:fs');
const path = require('node:path');

const MAX_MEMBERS = 12;
const MAX_COMPANIONS = 4;
const MAX_TEXT_LENGTH = 80;
const MAX_PORTRAIT_BYTES = 12_000_000;
const FOOTER_BYTES = 65_536;
const DEFAULT_DATA_ROOT = '/foundry/foundrydata/Data';
const DEFAULT_CLASSIC_LEVEL_PATH = '/foundry/foundryvtt/node_modules/classic-level';

class PartyExtractError extends Error {
  constructor(code) {
    super(code);
    this.code = code;
  }
}

function text(value) {
  if (typeof value !== 'string') return '';
  const clean = value.replace(/[\p{Cc}\p{Cs}\p{Zl}\p{Zp}]/gu, '').replace(/\p{Zs}+/gu, ' ').trim();
  return Array.from(clean).slice(0, MAX_TEXT_LENGTH).join('').trimEnd();
}

function ref(value) {
  return typeof value === 'string' ? /^(?:Actor\.)?([\w-]+)$/.exec(value)?.[1] : undefined;
}

function inside(root, file) {
  const rel = path.relative(root, file);
  return !!rel && !path.isAbsolute(rel) && rel !== '..' && !rel.startsWith('..' + path.sep);
}

function directory(dir, code) {
  try {
    if (fs.lstatSync(dir).isDirectory()) return fs.realpathSync(dir);
  } catch (err) {
    if (code === 'unreadable_actors_db' && err.code === 'ENOENT') throw new PartyExtractError('missing_actors_db');
  }
  throw new PartyExtractError(code);
}

async function snapshot(root, world, tempDir, classicLevelPath) {
  let source = root;
  for (const piece of ['worlds', world, 'data', 'actors']) {
    source = directory(path.join(source, piece), 'unreadable_actors_db');
  }
  const temp = directory(tempDir, 'invalid_temp_dir');
  if (!inside(root, source) || temp === source || inside(source, temp) || inside(temp, source)) {
    throw new PartyExtractError('invalid_temp_dir');
  }

  const copy = fs.mkdtempSync(path.join(temp, 'actors-'));
  try {
    for (const entry of fs.readdirSync(source, { withFileTypes: true })) {
      if (!entry.isFile()) throw new PartyExtractError('unreadable_actors_db');
      if (entry.name === 'LOCK') continue;
      const to = path.join(copy, entry.name);
      fs.copyFileSync(path.join(source, entry.name), to, fs.constants.COPYFILE_EXCL);
      fs.chmodSync(to, 0o600);
    }
    const { ClassicLevel } = require(classicLevelPath);
    const db = new ClassicLevel(copy, { createIfMissing: false, valueEncoding: 'buffer' });
    try {
      await db.open();
      return await readParty(db);
    } finally {
      await db.close();
    }
  } catch (err) {
    if (err instanceof PartyExtractError) throw err;
    throw new PartyExtractError('unreadable_actors_db');
  } finally {
    fs.rmSync(copy, { recursive: true, force: true });
  }
}

async function readParty(db) {
  const actors = new Map();
  const items = new Map();
  const utf8 = new TextDecoder('utf-8', { fatal: true });
  let sheet;
  let actorCount = 0;
  let records = 0;
  for await (const [key, raw] of db.iterator()) {
    records++;
    const doc = JSON.parse(utf8.decode(raw));
    const actor = /^!actors!([\w-]+)$/.exec(key);
    const item = /^!actors\.items!([\w-]+)\.([\w-]+)$/.exec(key);
    if (!actor && !item) {
      if (key.startsWith('!actors!') || key.startsWith('!actors.items!')) throw new PartyExtractError('unreadable_actors_db');
      continue;
    }
    if (!doc || typeof doc !== 'object' || Array.isArray(doc) || (doc._id !== undefined && doc._id !== (actor?.[1] ?? item[2]))) {
      throw new PartyExtractError('unreadable_actors_db');
    }
    if (item) {
      if (doc.type !== 'ancestry' && doc.type !== 'class') continue;
      const info = items.get(item[1]) ?? {};
      info[doc.type] = Object.hasOwn(info, doc.type) ? '' : text(doc.name).toLowerCase();
      items.set(item[1], info);
      continue;
    }
    actorCount++;
    if (doc.type === 'party') {
      if (sheet) throw new PartyExtractError('ambiguous_party');
      sheet = doc.system?.details?.members;
      if (!Array.isArray(sheet)) throw new PartyExtractError('invalid_party_members');
    } else if (doc.type === 'character' || doc.type === 'familiar') {
      const name = text(doc.name);
      if (!name) continue;
      const helper = doc.flags?.['pf2e-eidolon-helper'];
      actors.set(actor[1], {
        id: actor[1], name, type: doc.type, img: doc.img, level: doc.system?.details?.level?.value,
        owner: ref(doc.type === 'familiar' ? doc.system?.master?.id : helper?.summoner),
        eidolon: ref(helper?.eidolon),
      });
    }
  }
  if (records && !actorCount) throw new PartyExtractError('unreadable_actors_db');
  return { actors, items, sheet: sheet ?? [] };
}

function roster(actors, sheet) {
  const order = new Map();
  for (const member of sheet) {
    const uuid = member?.uuid;
    const id = ref(uuid);
    if (!id || !uuid.startsWith('Actor.')) throw new PartyExtractError('invalid_party_members');
    if (actors.has(id) && !order.has(id)) order.set(id, order.size);
  }
  const characters = [...order.keys()].map(id => actors.get(id)).filter(a => a.type === 'character');
  const owners = new Set(characters.map(a => a.id));
  const linked = new Map();
  for (const actor of actors.values()) {
    if (actor.id !== actor.owner && owners.has(actor.owner)) linked.set(actor.id, actor.owner);
  }
  for (const actor of characters) {
    const id = actor.eidolon;
    if (id !== actor.id && actors.get(id)?.type === 'character' && !linked.has(id)) linked.set(id, actor.id);
  }

  // Only a top-level character can own a companion. Ignore cycles and chains.
  const children = new Map();
  for (const [id, owner] of linked) {
    if (linked.has(owner)) continue;
    if (!children.has(owner)) children.set(owner, []);
    children.get(owner).push(actors.get(id));
  }
  const members = characters.filter(a => !linked.has(a.id) || linked.has(linked.get(a.id))).slice(0, MAX_MEMBERS);
  return members.map(member => {
    const companions = children.get(member.id) ?? [];
    companions.sort((a, b) => (order.get(a.id) ?? Infinity) - (order.get(b.id) ?? Infinity)
      || a.name.toLowerCase().localeCompare(b.name.toLowerCase(), 'en'));
    return { member, companions: companions.slice(0, MAX_COMPANIONS) };
  });
}

function imageFormat(bytes) {
  if (bytes.subarray(0, 8).equals(Buffer.from('89504e470d0a1a0a', 'hex'))) return 'png';
  if (bytes.subarray(0, 3).equals(Buffer.from('ffd8ff', 'hex'))) return 'jpeg';
  if (bytes.toString('latin1', 0, 4) === 'RIFF' && bytes.toString('latin1', 8, 12) === 'WEBP') return 'webp';
}

function portrait(root, img) {
  if (typeof img !== 'string' || !img || /[?#]/.test(img)) return;
  let fd;
  try {
    const pieces = img.split('/').map(decodeURIComponent);
    if (pieces.some(s => !s || s === '.' || s === '..' || /[\/\\\p{Cc}]/u.test(s))) return;
    if (/^[a-z][a-z0-9+.-]*:/i.test(pieces[0])) return;
    const excluded = /^(icons|modules|systems)$/i;
    if (excluded.test(pieces[0])) return;
    const file = fs.realpathSync(path.join(root, ...pieces));
    if (!inside(root, file) || excluded.test(path.relative(root, file).split(path.sep)[0])) return;
    fd = fs.openSync(file, fs.constants.O_RDONLY | fs.constants.O_NOFOLLOW | fs.constants.O_NONBLOCK);
    const stat = fs.fstatSync(fd);
    if (!stat.isFile() || stat.size < 3 || stat.size > MAX_PORTRAIT_BYTES) return;
    const bytes = Buffer.allocUnsafe(stat.size);
    for (let offset = 0; offset < bytes.length;) {
      const count = fs.readSync(fd, bytes, offset, bytes.length - offset);
      if (!count) return;
      offset += count;
    }
    if (fs.fstatSync(fd).size !== bytes.length) return;
    const format = imageFormat(bytes);
    if (format) return { format, contentType: 'image/' + format, bytes };
  } catch {
    return;
  } finally {
    if (fd !== undefined) fs.closeSync(fd);
  }
}

async function extractParty({ world, tempDir, dataRoot = DEFAULT_DATA_ROOT,
  classicLevelPath = DEFAULT_CLASSIC_LEVEL_PATH, onPortrait }) {
  if (typeof world !== 'string' || !/^[a-z0-9][a-z0-9-]{0,63}$/.test(world)) throw new PartyExtractError('invalid_world');
  const root = directory(dataRoot, 'invalid_data_root');
  const { actors, items, sheet } = await snapshot(root, world, tempDir, classicLevelPath);

  function entry(actor, id) {
    const image = portrait(root, actor.img);
    if (image && onPortrait?.({ id, ...image })?.then) throw new PartyExtractError('invalid_options');
    return { id, name: actor.name, portrait: !!image };
  }

  return roster(actors, sheet).map(({ member, companions }, i) => {
    const id = 'm' + (i + 1);
    const result = entry(member, id);
    const info = items.get(member.id);
    if (Number.isSafeInteger(member.level) && member.level >= 0 && info?.ancestry && info.class) {
      result.summary = text('Level ' + member.level + ' ' + info.ancestry + ' ' + info.class);
    }
    result.companions = companions.map((actor, j) => entry(actor, id + 'c' + (j + 1)));
    return result;
  });
}

// The original portraits in member order, then a fixed-size JSON footer. The
// controller finds everything from the footer, so half an export has none.
async function writeExport({ output, ...options }) {
  const lengths = [];
  const fd = fs.openSync(output, 'wx', 0o600);
  try {
    const members = await extractParty({
      ...options,
      onPortrait({ bytes }) {
        fs.writeFileSync(fd, bytes);
        lengths.push(bytes.length);
      },
    });
    const manifest = { export: randomUUID(), exported_at: new Date().toISOString().slice(0, 19) + 'Z', members };
    const footer = Buffer.alloc(FOOTER_BYTES, ' ');
    const json = Buffer.from(JSON.stringify({ manifest, lengths }));
    if (json.length > FOOTER_BYTES) throw new PartyExtractError('manifest_too_large');
    json.copy(footer);
    fs.writeFileSync(fd, footer);
    return { members: members.length, companions: members.flatMap(m => m.companions).length, portraits: lengths.length };
  } finally {
    fs.closeSync(fd);
  }
}

// node foundry-party.cjs WORLD TEMP_DIR OUTPUT [DATA_ROOT [CLASSIC_LEVEL]]
// Prints counts only. It loads Foundry's modules, so it refuses to run as root.
async function main([world, tempDir, output, dataRoot, classicLevelPath]) {
  try {
    if (process.getuid() === 0) throw new PartyExtractError('refuses_root');
    if (!output) throw new PartyExtractError('invalid_options');
    const counts = await writeExport({ world, tempDir, output, dataRoot, classicLevelPath });
    console.log(Object.entries(counts).map(([name, count]) => name + '=' + count).join(' '));
  } catch (err) {
    console.error(err instanceof PartyExtractError ? err.code : 'export_failed');
    process.exitCode = 1;
  }
}

if (require.main === module) main(process.argv.slice(2));

module.exports = { extractParty, writeExport, PartyExtractError, MAX_MEMBERS, MAX_COMPANIONS, MAX_TEXT_LENGTH, MAX_PORTRAIT_BYTES };
