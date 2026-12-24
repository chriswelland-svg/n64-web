import { openRom, RomError } from "./rom.js";
import {
  saveCode, setSaveCode, listSaves, fetchSave, storeSave, deleteSave,
  getUnsent, clearUnsent, sameBytes, GameSaveSync,
} from "./saves.js";

const EMULATOR = "emulator/4.2.3/";
const CHECK_EVERY = 5000; // how often to look for a new in-game save, in ms
const SLOTS = [1, 2, 3, 4];
const SAVE_SIZE = 296960; // the core keeps every kind of cartridge save and four Controller Paks in one file

const $ = (id) => document.getElementById(id);
const when = (date) => new Date(date).toLocaleString([], { dateStyle: "medium", timeStyle: "short" });
const size = (n) => (n < 1e6 ? `${Math.max(1, Math.round(n / 1e3))} KB` : `${(n / 1e6).toFixed(1)} MB`);

function element(tag, props = {}, ...children) {
  const e = Object.assign(document.createElement(tag), props);
  e.append(...children);
  return e;
}

// ---- Front page --------------------------------------------------------------------------------

async function showSaves() {
  const list = $("saves");
  let saves;
  try {
    saves = await listSaves();
  } catch (e) {
    list.replaceChildren(element("li", { className: "problem", textContent: e.message }));
    return;
  }
  const games = Map.groupBy ? Map.groupBy(saves, (s) => s.game) : new Map();
  if (!Map.groupBy) for (const s of saves) games.set(s.game, [...(games.get(s.game) ?? []), s]);
  const rows = [...games].map(([game, kinds]) => {
    const latest = kinds.reduce((a, b) => (a.updated > b.updated ? a : b));
    const states = kinds.filter((k) => k.kind !== "game").length;
    const total = kinds.reduce((n, k) => n + k.size, 0);
    const about = [when(latest.updated), states && `${states} save state${states > 1 ? "s" : ""}`, size(total)];
    const title = latest.title || "Untitled game";
    const remove = element("button", { textContent: "Delete", ariaLabel: `Delete saves for ${title}` });
    remove.onclick = async () => {
      if (!confirm(`Delete every save for ${title}? This can't be undone.`)) return;
      try {
        await deleteSave(game);
        await clearUnsent(game);
      } catch (e) {
        alert(e.message);
      }
      showSaves();
    };
    const text = element("div", {}, element("strong", { textContent: title }),
      element("span", { className: "hint", textContent: about.filter(Boolean).join(" · ") }));
    return { updated: latest.updated, row: element("li", {}, text, remove) };
  });
  rows.sort((a, b) => (a.updated < b.updated ? 1 : -1));
  list.replaceChildren(...rows.map((r) => r.row));
  $("no-saves").hidden = rows.length > 0;
}

function problem(text) {
  $("problem").textContent = text;
  $("problem").hidden = !text;
}

let choosing = 0;
async function choose(file) {
  if (!file) return;
  const turn = ++choosing;
  problem("");
  $("ready").hidden = false;
  $("ready-title").textContent = file.name;
  $("ready-save").textContent = "Opening…";
  $("ready-actions").replaceChildren();
  let rom;
  try {
    rom = await openRom(file);
  } catch (e) {
    if (turn !== choosing) return;
    $("ready").hidden = true;
    problem(e instanceof RomError ? e.message : "That file couldn't be read.");
    if (!(e instanceof RomError)) console.error(e);
    return;
  }
  if (turn === choosing) await prepare(rom, turn);
}

/** Works out which save to start from, then offers to play. */
async function prepare(rom, turn) {
  $("ready-title").textContent = rom.title;
  $("ready-save").textContent = "Looking for your save…";
  $("ready-actions").replaceChildren();
  let remote = null;
  let failure = "";
  try {
    remote = await fetchSave(rom.id, "game");
  } catch (e) {
    failure = e.message;
  }
  const unsent = await getUnsent(rom.id);
  if (turn !== choosing) return;

  // Must run inside the click: browsers only allow sound after one.
  const button = (textContent, start, primary = true) =>
    element("button", { textContent, className: primary ? "primary" : "", onclick: () => play(rom, start) });
  const fromServer = { bytes: remote?.bytes, version: remote?.version ?? "" };
  const fromHere = unsent && { bytes: remote?.bytes, version: unsent.version, newer: unsent.bytes };
  const offer = (text, ...buttons) => {
    $("ready-save").textContent = text;
    $("ready-actions").replaceChildren(...buttons);
    if (!failure) $("ready-actions").append(element("button", { textContent: "Use a save file…", onclick: () => $("save-file").click() }));
    buttons[0].focus();
  };

  // Only before the game starts: swapping it later needs a reset, which can crash the game.
  $("save-file").onchange = async (e) => {
    const file = e.target.files[0];
    e.target.value = "";
    if (!file || turn !== choosing) return;
    if (file.size !== SAVE_SIZE) {
      problem(`That isn't a save downloaded from here: those are ${SAVE_SIZE} bytes, and this is ${file.size}.`);
      return;
    }
    problem("");
    const bytes = new Uint8Array(await file.arrayBuffer());
    const replaces = remote || unsent ? " It replaces the save you have now." : "";
    offer(`Starts from ${file.name}.${replaces}`, button("Play", { ...fromServer, newer: bytes }));
  };

  if (failure) {
    const again = element("button", { textContent: "Try again", className: "primary", onclick: () => prepare(rom, turn) });
    // Without knowing the server's version, saving would either fail or ask about a conflict: both are safe.
    const local = unsent ? { ...fromHere, bytes: undefined } : { version: "" };
    offer(`${failure} You can play anyway, but ${unsent ? "you'd start from the last save in this browser" : "you'd start without your save"}.`,
      again, button("Play anyway", local, false));
  } else if (unsent && !sameBytes(unsent.bytes, remote?.bytes)) {
    if (unsent.version === fromServer.version || !remote) {
      offer(`Carries on from your save of ${when(unsent.time)}.`, button("Play", { ...fromHere, version: fromServer.version }));
    } else {
      const mine = button(`Use this browser's (${when(unsent.time)})`, { ...fromHere, version: "*" });
      const theirs = button(`Use the server's (${when(remote.updated)})`, fromServer);
      offer("There are two different saves. The one in this browser never reached the server, and the game was saved somewhere else too. The one you don't pick is replaced.", mine, theirs);
    }
  } else {
    if (unsent) clearUnsent(rom.id);
    offer(remote ? `Carries on from your save of ${when(remote.updated)}.` : "No save yet, so it starts from the beginning.", button("Play", fromServer));
  }
}

$("file").onchange = (e) => {
  choose(e.target.files[0]);
  e.target.value = ""; // so choosing the same file again works
};
for (const type of ["dragover", "dragleave", "drop"]) {
  $("home").addEventListener(type, (e) => {
    e.preventDefault();
    $("drop").classList.toggle("over", type === "dragover");
    if (type === "drop") choose(e.dataTransfer.files[0]);
  });
}

$("code").value = saveCode();
$("code").onfocus = (e) => e.target.select();
$("code-form").onsubmit = (e) => {
  e.preventDefault();
  try {
    setSaveCode($("code").value);
  } catch (error) {
    $("code-note").textContent = error.message;
    return;
  }
  $("code").value = saveCode();
  $("code-note").textContent = "Now using this code.";
  choosing++; // a game that's ready to play was looked up under the old code
  $("ready").hidden = true;
  showSaves();
};
showSaves();

// ---- Playing -----------------------------------------------------------------------------------

// Defaults only. What the player changes in the emulator's control settings wins.
const KEYS = {
  0: ["x", "BUTTON_2"], 1: ["c", "BUTTON_4"], 3: ["enter", "START"],
  4: ["t", "DPAD_UP"], 5: ["g", "DPAD_DOWN"], 6: ["f", "DPAD_LEFT"], 7: ["h", "DPAD_RIGHT"],
  10: ["a", "LEFT_TOP_SHOULDER"], 11: ["s", "RIGHT_TOP_SHOULDER"], 12: ["z", "LEFT_BOTTOM_SHOULDER"],
  16: ["right arrow", "LEFT_STICK_X:+1"], 17: ["left arrow", "LEFT_STICK_X:-1"],
  18: ["down arrow", "LEFT_STICK_Y:+1"], 19: ["up arrow", "LEFT_STICK_Y:-1"],
  20: ["l", "RIGHT_STICK_X:+1"], 21: ["j", "RIGHT_STICK_X:-1"],
  22: ["k", "RIGHT_STICK_Y:+1"], 23: ["i", "RIGHT_STICK_Y:-1"],
  24: ["1"], 25: ["2"],
};

function controls() {
  const player = {};
  for (let i = 0; i < 30; i++) {
    const [value = "", value2 = ""] = KEYS[i] ?? [];
    player[i] = { value, value2 };
  }
  const pads = structuredClone(player);
  for (const key in pads) pads[key].value = ""; // players 2 to 4 have gamepads only
  return { 0: player, 1: pads, 2: structuredClone(pads), 3: structuredClone(pads) };
}

function loadTag(tag, props) {
  return new Promise((resolve, reject) => {
    const e = element(tag, props);
    e.onload = resolve;
    e.onerror = () => reject(new Error("The emulator didn't load. Check the connection and reload the page."));
    document.head.append(e);
  });
}

let game; // { rom, sync, emulator } once a ROM is running
let leaving = false;

function setStatus(state, detail = "") {
  const text = { saving: "Saving…", saved: "Saved", failed: "Not saved to the server yet", conflict: "Two different saves" };
  $("status").className = state;
  $("status").textContent = text[state];
  $("status").title = detail;
  $("conflict").hidden = state !== "conflict";
  if (state === "conflict" && !$("dialog").open) openDialog();
}

async function play(rom, start) {
  choosing++;
  $("home").hidden = true;
  $("play").hidden = false;
  $("play-title").textContent = document.title = rom.title;
  const sync = new GameSaveSync({ game: rom.id, title: rom.title, bytes: start.bytes, version: start.version, onStatus: setStatus });
  const save = start.newer ?? start.bytes;
  try {
    await Promise.all([
      loadTag("link", { rel: "stylesheet", href: EMULATOR + "emulator.css" }),
      loadTag("script", { src: EMULATOR + "emulator.js" }),
    ]);
  } catch (e) {
    $("game").replaceChildren(element("p", { className: "problem", textContent: e.message }));
    return;
  }

  const emulator = new window.EmulatorJS("#game", {
    dataPath: new URL(EMULATOR, location.href).pathname,
    system: "mupen64plus_next",
    controlScheme: "n64",
    gameUrl: new File([rom.bytes], rom.id + ".z64"),
    gameName: rom.id,
    startOnLoad: true,
    disableDatabases: true, // never keeps the ROM in this browser either
    defaultControllers: controls(),
    color: "#2f66dd",
    backgroundColor: "#000",
    buttonOpts: {
      saveSavFiles: false, loadSavFiles: false, cacheManager: false, netplay: false, exitEmulation: false,
    },
    hideSettings: ["retroarch_core", "save-state-slot", "save-state-location", "save-save-interval"],
    shaders: window.EJS_SHADERS,
  });
  window.EJS_emulator = emulator;
  game = { rom, sync, emulator };

  // The emulator keeps its own copy of the save in this browser. Ours decides, so replace it
  // after the emulator has read its copy and before the game boots.
  const savePath = `/data/saves/Mupen64Plus-Next/${rom.id}.srm`;
  emulator.on("saveDatabaseLoaded", (fs) => {
    if (fs.analyzePath(savePath).exists) fs.unlink(savePath);
    fs.mkdirTree("/data/saves/Mupen64Plus-Next");
    if (save) fs.writeFile(savePath, save);
  });
  emulator.on("start", () => {
    const manager = emulator.gameManager;
    // Only if a different emulator version keeps saves elsewhere. Without this the game would
    // start blank, and that blank save would then replace the real one.
    if (save && manager.getSaveFilePath() !== savePath) {
      manager.writeFile(manager.getSaveFilePath(), save);
      manager.loadSaveFiles();
      manager.restart();
    }
    manager.quickSave = () => {
      saveState(1).then(() => emulator.displayMessage("Saved state 1"), (e) => emulator.displayMessage(e.message));
      return true;
    };
    manager.quickLoad = () => {
      loadState(1).then(() => emulator.displayMessage("Loaded state 1"), (e) => emulator.displayMessage(e.message));
    };
    if (start.newer) sync.update(save);
    setInterval(checkSave, CHECK_EVERY);
  });
  emulator.on("saveState", openDialog);
  emulator.on("loadState", openDialog);
}

const readSave = () => (game?.emulator.started ? game.emulator.gameManager.getSaveFile() : null);

function checkSave() {
  if (leaving) return Promise.resolve();
  return game.sync.update(readSave());
}

function checkBeforeLeaving() {
  if (!game?.emulator.started || leaving) return;
  game.sync.update(readSave(), true);
}
// Registered before the emulator's own beforeunload handler, which shuts the game down.
window.addEventListener("beforeunload", () => {
  checkBeforeLeaving();
  leaving = true;
});
window.addEventListener("pagehide", checkBeforeLeaving);
document.addEventListener("visibilitychange", () => document.hidden && checkBeforeLeaving());

/** Starting another game needs a fresh page: the emulator can only be set up once. */
$("exit").onclick = async () => {
  if (game?.emulator.started) {
    $("exit").disabled = true;
    // Don't wait for ever on a dead connection. The save is in this browser and goes up next time.
    await Promise.race([checkSave(), new Promise((r) => setTimeout(r, 5000))]);
  }
  location.reload();
};

// ---- Saves dialog ------------------------------------------------------------------------------

async function saveState(slot) {
  const { rom, emulator } = game;
  let state;
  try {
    state = emulator.gameManager.getState();
  } catch {
    throw new Error("The game can't be saved at this moment. Try again in a second.");
  }
  await storeSave(rom.id, "state" + slot, rom.title, state, "*");
}

async function loadState(slot) {
  const state = await fetchSave(game.rom.id, "state" + slot);
  if (!state) throw new Error(`There's nothing in state ${slot}.`);
  game.emulator.gameManager.loadState(state.bytes);
}

function note(text, bad = false) {
  $("dialog-note").textContent = text;
  $("dialog-note").className = bad ? "problem" : "";
}

let resumeAfter = false;
function openDialog() {
  const { emulator } = game ?? {};
  if (!emulator?.started || $("dialog").open) return;
  resumeAfter = !emulator.paused;
  if (resumeAfter) emulator.togglePlaying();
  note("");
  $("slots").replaceChildren();
  $("dialog").showModal();
  showSlots();
}
$("open-saves").onclick = openDialog;
$("dialog").onclose = () => {
  if (resumeAfter && game.emulator.paused) game.emulator.togglePlaying();
  $("game").focus();
};

async function showSlots() {
  let saves;
  try {
    saves = (await listSaves()).filter((s) => s.game === game.rom.id);
  } catch (e) {
    note(e.message, true);
    return;
  }
  $("slots").replaceChildren(...SLOTS.map((slot) => {
    const saved = saves.find((s) => s.kind === "state" + slot);
    const action = (textContent, disabled, run) => {
      const b = element("button", { textContent, disabled, ariaLabel: `${textContent} state ${slot}` });
      b.onclick = async () => {
        for (const other of $("slots").querySelectorAll("button")) other.disabled = true;
        note(`${textContent === "Save" ? "Saving" : "Loading"}…`);
        try {
          await run();
        } catch (e) {
          note(e.message, true);
        }
        if ($("dialog").open) showSlots();
      };
      return b;
    };
    const text = element("div", {}, element("strong", { textContent: `State ${slot}` }),
      element("span", { className: "hint", textContent: saved ? `${when(saved.updated)} · ${size(saved.size)}` : "Empty" }));
    return element("li", {}, text,
      action("Save", false, async () => {
        if (saved && !confirm(`Replace state ${slot} from ${when(saved.updated)}?`)) return note("");
        await saveState(slot);
        note(`Saved state ${slot}.`);
      }),
      action("Load", !saved, async () => {
        await loadState(slot);
        resumeAfter = true;
        $("dialog").close();
      }));
  }));
}

$("save-download").onclick = () => {
  const bytes = readSave();
  if (!bytes) return note("This game hasn't saved anything yet.", true);
  const url = URL.createObjectURL(new Blob([bytes]));
  element("a", { href: url, download: game.rom.title + ".srm" }).click();
  setTimeout(() => URL.revokeObjectURL(url), 10000);
};

$("keep-mine").onclick = () => {
  $("conflict").hidden = true;
  game.sync.overwrite();
};
$("keep-theirs").onclick = async () => {
  if (!confirm("Switch to the other save? This restarts the game and drops the save in this browser.")) return;
  leaving = true; // nothing may be written after this
  await clearUnsent(game.rom.id);
  location.reload();
};
