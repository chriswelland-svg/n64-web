// Requests to the server. Every one carries the save code, which decides whose saves are used.

const CODE_KEY = "n64-save-code";

export function saveCode() {
  let code = localStorage.getItem(CODE_KEY);
  if (!code) {
    const letters = "abcdefghjkmnpqrstuvwxyz23456789"; // no look-alikes
    const picked = [];
    while (picked.length < 16) {
      const [n] = crypto.getRandomValues(new Uint8Array(1));
      if (n < 248) picked.push(letters[n % 31]); // 248 is a multiple of 31, so all are equally likely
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

export class ServerError extends Error {
  constructor(status, text) {
    super(text.trim() || `The server answered with error ${status}.`);
    this.status = status;
  }
}

export async function call(method, path, body, headers = {}) {
  let res;
  try {
    res = await fetch("api/" + path, { method, body, headers: { "X-Save-Code": encodeURIComponent(saveCode()), ...headers } });
  } catch {
    throw new Error("Can't reach the server.");
  }
  if (!res.ok) throw new ServerError(res.status, res.headers.get("Content-Type")?.startsWith("text/plain") ? await res.text() : "");
  return res;
}

/** Sends a ROM. Returns { done, cancel }; done resolves to the ROM's { game, title }. */
export function uploadROM(file, keep, onProgress) {
  const xhr = new XMLHttpRequest(); // fetch can't report progress
  const done = new Promise((resolve, reject) => {
    xhr.upload.onprogress = (e) => e.lengthComputable && onProgress(e.loaded / e.total);
    xhr.onload = () => (xhr.status === 200 ? resolve(JSON.parse(xhr.responseText)) : reject(new ServerError(xhr.status, xhr.responseText.startsWith("<") ? "" : xhr.responseText)));
    xhr.onerror = () => reject(new Error("The upload was cut off. Check the connection and try again."));
    xhr.onabort = () => resolve(null);
  });
  xhr.open("POST", `api/roms?keep=${keep ? 1 : 0}&name=${encodeURIComponent(file.name)}`);
  xhr.setRequestHeader("X-Save-Code", encodeURIComponent(saveCode()));
  xhr.send(file);
  return { done, cancel: () => xhr.abort() };
}
