// Talks to the server about saves, and keeps a copy in this browser until the server has it.
import { gzip, inflate } from "./rom.js";

const CODE_KEY = "n64-save-code";
const MAX_SAVE = 64 * 1024 * 1024;

export class ConflictError extends Error {}

/** The save code decides whose saves you see. Each browser starts with its own random one. */
export function saveCode() {
  let code = localStorage.getItem(CODE_KEY);
  if (!code) {
    const letters = "abcdefghjkmnpqrstuvwxyz23456789"; // no look-alikes
    // 248 is the largest multiple of 31 in a byte, so every letter is equally likely.
    const picked = [];
    while (picked.length < 16) {
      const [n] = crypto.getRandomValues(new Uint8Array(1));
      if (n < 248) picked.push(letters[n % 31]);
    }
    code = picked.join("").replace(/(.{4})(?=.)/g, "$1-");
    localStorage.setItem(CODE_KEY, code);
  }
  return code;
}

export function setSaveCode(text) {
  const code = text.trim().toLowerCase();
  if (code.length < 6 || code.length > 100) throw new Error("Use between 6 and 100 characters.");
  localStorage.setItem(CODE_KEY, code);
}

async function call(method, path = "", { headers, ...options } = {}) {
  let res;
  try {
    res = await fetch("api/saves" + path, {
      method,
      headers: { "X-Save-Code": encodeURIComponent(saveCode()), ...headers },
      ...options,
    });
  } catch {
    throw new Error("Can't reach the server.");
  }
  if (res.status === 412) throw new ConflictError("This game was also saved somewhere else.");
  if (!res.ok && res.status !== 404) {
    const text = res.headers.get("Content-Type")?.startsWith("text/plain") ? (await res.text()).trim() : "";
    throw new Error(text ? `The server said: ${text}.` : `The server answered with error ${res.status}.`);
  }
  return res;
}

export async function listSaves() {
  return (await call("GET")).json();
}

/** Resolves to { bytes, version, updated }, or null when there's no such save. */
export async function fetchSave(game, kind) {
  const res = await call("GET", `/${game}/${kind}`);
  if (res.status === 404) return null;
  return {
    bytes: await inflate(await res.arrayBuffer(), "gzip", MAX_SAVE),
    version: res.headers.get("ETag"),
    updated: new Date(res.headers.get("Last-Modified")),
  };
}

/** Resolves to the new version. replaces: the version last seen, "" for none, "*" for any. */
export async function storeSave(game, kind, title, bytes, replaces, leaving = false) {
  const body = await gzip(bytes);
  const res = await call("PUT", `/${game}/${kind}`, {
    headers: { "X-Game-Title": encodeURIComponent(title), "X-Replaces": replaces },
    body,
    // Lets the request outlive the page. Browsers refuse it above 64 KB.
    keepalive: leaving && body.length < 60000,
  });
  if (res.status === 404) throw new Error("The server doesn't know that kind of save.");
  return res.headers.get("ETag");
}

export async function deleteSave(game, kind) {
  await call("DELETE", `/${game}${kind ? "/" + kind : ""}`);
}

// ---- Saves the server hasn't confirmed yet, in IndexedDB -------------------------------------

let database;
function store(mode, use) {
  database ??= new Promise((resolve, reject) => {
    const open = indexedDB.open("n64-unsent", 1);
    open.onupgradeneeded = () => open.result.createObjectStore("saves");
    open.onsuccess = () => resolve(open.result);
    open.onerror = () => reject(open.error);
  });
  return database.then(
    (db) =>
      new Promise((resolve, reject) => {
        const tx = db.transaction("saves", mode);
        const request = use(tx.objectStore("saves"));
        tx.oncomplete = () => resolve(request.result);
        tx.onerror = tx.onabort = () => reject(tx.error);
      }),
  );
}
const unsentKey = (game) => `${saveCode()}/${game}`;
export const getUnsent = (game) => store("readonly", (s) => s.get(unsentKey(game))).catch(() => undefined);
export const clearUnsent = (game) => store("readwrite", (s) => s.delete(unsentKey(game))).catch(() => {});
const setUnsent = (game, value) => store("readwrite", (s) => s.put(value, unsentKey(game))).catch(() => {});

export function sameBytes(a, b) {
  if (!a || !b || a.length !== b.length) return false;
  for (let i = 0; i < a.length; i++) if (a[i] !== b[i]) return false;
  return true;
}

/**
 * Copies the game's own save (what you'd find on the cartridge or Controller Pak) to the server
 * whenever it changes. Each change goes into this browser first, so losing the connection or
 * closing the tab at the wrong moment doesn't lose it.
 */
export class GameSaveSync {
  constructor({ game, title, bytes, version, onStatus }) {
    Object.assign(this, { game, title, version, onStatus });
    this.seen = bytes ?? null; // what the game last held
    this.sent = bytes ?? null; // what the server last confirmed
    this.conflict = false;
    this.queue = Promise.resolve();
  }

  get pending() {
    return !sameBytes(this.seen, this.sent) && this.seen !== null;
  }

  /** Call often. Does nothing when the save hasn't changed and nothing is waiting to be sent. */
  update(bytes, leaving = false) {
    if (bytes?.length && !sameBytes(bytes, this.seen)) {
      this.seen = bytes.slice();
      setUnsent(this.game, { bytes: this.seen, version: this.version, time: Date.now() });
    }
    return this.pending && !this.conflict ? this.flush(leaving) : this.queue;
  }

  flush(leaving = false) {
    this.queue = this.queue.then(() => (this.pending && !this.conflict ? this.#send(leaving) : undefined));
    return this.queue;
  }

  /** After a conflict: replace the server's save with this one. */
  overwrite() {
    this.conflict = false;
    this.version = "*";
    return this.flush();
  }

  async #send(leaving) {
    const bytes = this.seen;
    const before = this.tried;
    this.tried = bytes;
    if (!this.failed) this.onStatus("saving"); // a retry keeps saying it isn't saved until it is
    try {
      try {
        this.version = await storeSave(this.game, "game", this.title, bytes, this.version, leaving);
      } catch (e) {
        if (!(e instanceof ConflictError)) throw e;
        // It may be our own earlier upload, whose reply never arrived, or a deleted save.
        const there = await fetchSave(this.game, "game");
        if (there && !sameBytes(there.bytes, bytes) && !sameBytes(there.bytes, before)) throw e;
        this.version = await storeSave(this.game, "game", this.title, bytes, there?.version ?? "");
      }
      this.sent = bytes;
      if (this.pending) {
        // It changed again meanwhile: the copy here must name the version it now builds on.
        await setUnsent(this.game, { bytes: this.seen, version: this.version, time: Date.now() });
      } else {
        await clearUnsent(this.game);
      }
      this.failed = false;
      this.onStatus("saved");
    } catch (e) {
      this.conflict = e instanceof ConflictError;
      this.failed = !this.conflict;
      this.onStatus(this.conflict ? "conflict" : "failed", e.message);
    }
  }
}
