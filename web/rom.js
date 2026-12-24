// Opens ROM files in the browser. Everything here works on memory only.
// It avoids crypto.subtle, which browsers switch off on plain http:// addresses.

const MAX_ROM = 128 * 1024 * 1024; // the biggest cartridges were 64 MB
const ROM_NAME = /\.(z64|n64|v64|rom|bin)$/i;

export class RomError extends Error {}

/** Reads a .z64, .n64, .v64 or .zip file. Returns { id, title, bytes }, bytes in .z64 order. */
export async function openRom(file) {
  if (file.size > MAX_ROM) throw new RomError("That file is too big to be an N64 ROM.");
  let bytes = new Uint8Array(await file.arrayBuffer());
  let name = file.name;
  if (bytes[0] === 0x50 && bytes[1] === 0x4b) ({ name, bytes } = await unzipRom(bytes));
  bytes = toBigEndian(bytes);
  return { id: fingerprint(bytes), title: titleFrom(name), bytes };
}

/** N64 dumps come in three byte orders. The first four bytes say which. */
export function toBigEndian(bytes) {
  const magic = bytes.length >= 4096 ? ((bytes[0] << 24) | (bytes[1] << 16) | (bytes[2] << 8) | bytes[3]) >>> 0 : 0;
  if (magic === 0x80371240) return bytes;
  const out = new Uint8Array(bytes.length & ~3);
  if (magic === 0x37804012) {
    for (let i = 0; i < out.length; i += 2) {
      out[i] = bytes[i + 1];
      out[i + 1] = bytes[i];
    }
    return out;
  }
  if (magic === 0x40123780) {
    for (let i = 0; i < out.length; i += 4) {
      out[i] = bytes[i + 3];
      out[i + 1] = bytes[i + 2];
      out[i + 2] = bytes[i + 1];
      out[i + 3] = bytes[i];
    }
    return out;
  }
  throw new RomError("That doesn't look like an N64 ROM. Use a .z64, .n64 or .v64 file, or a .zip with one inside.");
}

/** 16 hex digits that identify a ROM, so its saves are found again whatever the file is called. */
export function fingerprint(bytes) {
  const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
  let a = 0xdeadbeef ^ bytes.length;
  let b = 0x41c6ce57 ^ bytes.length;
  for (let i = 0; i + 4 <= bytes.length; i += 4) {
    const word = view.getUint32(i, true);
    a = Math.imul(a ^ word, 2654435761);
    a ^= a >>> 15;
    b = Math.imul(b ^ word, 1597334677);
    b ^= b >>> 13;
  }
  a = Math.imul(a ^ (a >>> 16), 2246822507) ^ Math.imul(b ^ (b >>> 13), 3266489909);
  b = Math.imul(b ^ (b >>> 16), 2246822507) ^ Math.imul(a ^ (a >>> 13), 3266489909);
  return [a, b].map((n) => (n >>> 0).toString(16).padStart(8, "0")).join("");
}

export function titleFrom(name) {
  const base = name.split("/").pop().replace(/\.[^.]+$/, "");
  return base.replace(/_/g, " ").replace(/\s*[([][^)\]]*[)\]]/g, "").trim() || base || "Untitled game";
}

async function unzipRom(zip) {
  const view = new DataView(zip.buffer, zip.byteOffset, zip.byteLength);
  const broken = () => new RomError("That .zip file is damaged or in a format that can't be opened here.");
  // The directory is at the end, before a comment of up to 64 KB.
  let end = zip.length - 22;
  while (end >= 0 && end > zip.length - 65558 && view.getUint32(end, true) !== 0x06054b50) end--;
  if (end < 0 || view.getUint32(end, true) !== 0x06054b50) throw broken();
  let entry;
  try {
    let at = view.getUint32(end + 16, true);
    for (let left = view.getUint16(end + 10, true); left > 0 && !entry; left--) {
      if (view.getUint32(at, true) !== 0x02014b50) throw broken();
      const nameLength = view.getUint16(at + 28, true);
      const name = new TextDecoder().decode(zip.subarray(at + 46, at + 46 + nameLength));
      if (ROM_NAME.test(name) && !name.startsWith("__MACOSX/")) {
        const local = view.getUint32(at + 42, true);
        const start = local + 30 + view.getUint16(local + 26, true) + view.getUint16(local + 28, true);
        entry = {
          name,
          encrypted: view.getUint16(at + 8, true) & 1,
          method: view.getUint16(at + 10, true),
          size: view.getUint32(at + 24, true),
          data: zip.subarray(start, start + view.getUint32(at + 20, true)),
        };
      }
      at += 46 + nameLength + view.getUint16(at + 30, true) + view.getUint16(at + 32, true);
    }
  } catch (e) {
    throw e instanceof RomError ? e : broken();
  }
  if (!entry) throw new RomError("There's no N64 ROM inside that .zip.");
  if (entry.encrypted) throw new RomError("That .zip has a password. Unzip it first, then choose the ROM.");
  if (entry.size > MAX_ROM) throw new RomError("The file in that .zip is too big to be an N64 ROM.");
  if (entry.method === 0) return { name: entry.name, bytes: entry.data.slice() };
  if (entry.method !== 8) throw broken();
  try {
    return { name: entry.name, bytes: await inflate(entry.data, "deflate-raw", MAX_ROM) };
  } catch {
    throw broken();
  }
}

export async function inflate(data, format, max) {
  const reader = new Blob([data]).stream().pipeThrough(new DecompressionStream(format)).getReader();
  const chunks = [];
  let size = 0;
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    size += value.length;
    if (size > max) {
      reader.cancel();
      throw new Error("too big");
    }
    chunks.push(value);
  }
  return new Uint8Array(await new Blob(chunks).arrayBuffer());
}

export async function gzip(data) {
  const stream = new Blob([data]).stream().pipeThrough(new CompressionStream("gzip"));
  return new Uint8Array(await new Response(stream).arrayBuffer());
}
