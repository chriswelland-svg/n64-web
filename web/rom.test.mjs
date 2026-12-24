// node --test web/rom.test.mjs
import assert from "node:assert/strict";
import test from "node:test";
import { deflateRawSync } from "node:zlib";
import { fingerprint, openRom, RomError, titleFrom } from "./rom.js";

const rom = new Uint8Array(8192).map((_, i) => (i * 31) & 255);
rom.set([0x80, 0x37, 0x12, 0x40]);
const reorder = (order) => rom.map((_, i) => rom[(i & ~3) + order[i & 3]]);
const file = (name, bytes) => new File([bytes], name);

function zip(name, data, method) {
  const body = method === 8 ? deflateRawSync(data) : Buffer.from(data);
  const local = Buffer.alloc(30 + name.length);
  local.writeUInt32LE(0x04034b50, 0);
  local.writeUInt16LE(name.length, 26);
  local.write(name, 30);
  const entry = Buffer.alloc(46 + name.length);
  entry.writeUInt32LE(0x02014b50, 0);
  entry.writeUInt16LE(method, 10);
  entry.writeUInt32LE(body.length, 20);
  entry.writeUInt32LE(data.length, 24);
  entry.writeUInt16LE(name.length, 28);
  entry.write(name, 46);
  const end = Buffer.alloc(22);
  end.writeUInt32LE(0x06054b50, 0);
  end.writeUInt16LE(1, 10);
  end.writeUInt32LE(local.length + body.length, 16);
  return Buffer.concat([local, body, entry, end]);
}

test("every byte order and zip gives the same ROM and id", async () => {
  const files = [
    file("a.z64", rom),
    file("b.v64", reorder([1, 0, 3, 2])),
    file("c.n64", reorder([3, 2, 1, 0])),
    file("d.zip", zip("folder/game.z64", rom, 8)),
    file("e.zip", zip("game.v64", reorder([1, 0, 3, 2]), 0)),
  ];
  for (const f of files) {
    const opened = await openRom(f);
    assert.deepEqual(opened.bytes, rom, f.name);
    assert.equal(opened.id, fingerprint(rom), f.name);
    assert.match(opened.id, /^[0-9a-f]{16}$/);
  }
});

test("one changed byte gives another id", () => {
  const other = rom.slice();
  other[8191] ^= 1;
  assert.notEqual(fingerprint(other), fingerprint(rom));
});

test("files that aren't ROMs are explained", async () => {
  const bad = [
    file("empty.z64", new Uint8Array()),
    file("photo.z64", new Uint8Array(9000)),
    file("notes.zip", zip("notes.txt", rom, 8)),
    file("cut.zip", zip("game.z64", rom, 8).subarray(0, 60)),
  ];
  for (const f of bad) await assert.rejects(openRom(f), RomError, f.name);
});

test("titles lose the dump tags", () => {
  assert.equal(titleFrom("Some_Game 64 (USA) (Rev 1) [!].z64"), "Some Game 64");
  assert.equal(titleFrom("(U).z64"), "(U)");
});
