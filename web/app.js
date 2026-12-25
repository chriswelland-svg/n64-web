import { call, saveCode, setSaveCode, uploadROM } from "./api.js";
import { bind, binding, CONTROLS, describe, Input, nextInput, resetControls } from "./input.js";
import { Stream } from "./stream.js";

const SLOTS = [1, 2, 3, 4];

const $ = (id) => document.getElementById(id);
const when = (date) => new Date(date).toLocaleString([], { dateStyle: "medium", timeStyle: "short" });
const size = (n) => (n < 1e6 ? `${Math.max(1, Math.round(n / 1e3))} KB` : `${(n / 1e6).toFixed(1)} MB`);

function element(tag, props = {}, ...children) {
  const e = Object.assign(document.createElement(tag), props);
  e.append(...children);
  return e;
}

function row(title, about, ...buttons) {
  return element("li", {}, element("div", {}, element("strong", { textContent: title }), element("span", { className: "hint", textContent: about })), ...buttons);
}

function button(textContent, label, onclick, className = "") {
  return element("button", { textContent, ariaLabel: `${textContent}: ${label}`, className, onclick });
}

// ---- Front page --------------------------------------------------------------------------------

/** Runs something from a list button, then shows the lists again. */
const thenRefresh = (work) => async () => {
  problem("");
  try {
    await work();
  } catch (e) {
    problem(e.message);
  }
  refresh();
};

async function refresh() {
  let home;
  try {
    home = await (await call("GET", "home")).json();
  } catch (e) {
    problem(e.message);
    return;
  }
  $("renderer").textContent = home.software
    ? "This server is drawing games on its processor. If it has a graphics card, see “Use the graphics card” in the README."
    : `Games are drawn on this server's ${home.renderer}.`;
  $("renderer").textContent += ` Version ${home.version}.`;
  $("cards").replaceChildren(...home.cards.map((card) => element("li", { textContent: card })));

  $("running").hidden = !home.running.length;
  $("running-list").replaceChildren(...home.running.map((g) =>
    row(g.title, "Paused where you left it",
      button("Continue", g.title, () => play(g.game, g.title), "primary"),
      button("Close", g.title, thenRefresh(() => call("POST", `play/${g.game}/exit`))))));

  $("no-roms").hidden = home.roms.length > 0;
  $("roms").replaceChildren(...home.roms.map((rom) =>
    row(rom.title, size(rom.size),
      button("Play", rom.title, () => play(rom.game, rom.title), "primary"),
      button("Delete", `the ROM of ${rom.title}`, () => {
        if (confirm(`Delete ${rom.title} from the server, for everyone? Saves are kept.`)) thenRefresh(() => call("DELETE", `roms/${rom.game}`))();
      }))));

  const games = new Map();
  for (const s of home.saves) games.set(s.game, [...(games.get(s.game) ?? []), s]);
  const rows = [...games].map(([game, saves]) => {
    const title = saves[0].title || "Untitled game";
    const updated = saves.map((s) => s.updated).sort().at(-1);
    const states = saves.filter((s) => s.kind !== "game").length;
    const about = [when(updated), states && `${states} save state${states > 1 ? "s" : ""}`].filter(Boolean).join(" · ");
    return { updated, item: row(title, about,
      button("Download", `save of ${title}`, thenRefresh(async () => {
        const url = URL.createObjectURL(await (await call("GET", `saves/${game}`)).blob());
        element("a", { href: url, download: title + ".srm" }).click();
        setTimeout(() => URL.revokeObjectURL(url), 10000);
      })),
      button("Replace", `save of ${title} with a file`, () => {
        $("save-file").onchange = (e) => {
          const file = e.target.files[0];
          e.target.value = "";
          if (file && confirm(`Replace the save of ${title} with ${file.name}?`))
            thenRefresh(() => call("PUT", `saves/${game}`, file, { "X-Game-Title": encodeURIComponent(title) }))();
        };
        $("save-file").click();
      }),
      button("Delete", `saves of ${title}`, () => {
        if (confirm(`Delete every save of ${title}? This can't be undone.`)) thenRefresh(() => call("DELETE", `saves/${game}`))();
      })) };
  });
  rows.sort((a, b) => (a.updated < b.updated ? 1 : -1));
  $("saves").replaceChildren(...rows.map((r) => r.item));
  $("no-saves").hidden = rows.length > 0;
}

function problem(text) {
  $("problem").textContent = text;
  $("problem").hidden = !text;
}

// ---- Adding a ROM ------------------------------------------------------------------------------

let chosen, upload;

function choose(file) {
  if (!file || upload) return;
  problem("");
  chosen = file;
  $("chosen").hidden = false;
  $("chosen-name").textContent = file.name;
  $("chosen-actions").hidden = false;
  $("uploading").hidden = true;
  $("keep").focus();
}

async function send(keep) {
  if (upload) return;
  $("chosen-actions").hidden = true;
  $("uploading").hidden = false;
  const progress = (done) => {
    $("progress").value = done;
    $("progress-text").textContent = done < 1 ? `Uploading… ${Math.floor(done * 100)}%` : "Checking the ROM…";
  };
  progress(0);
  upload = uploadROM(chosen, keep, progress);
  let rom;
  try {
    rom = await upload.done;
  } catch (e) {
    problem(e.message);
  }
  upload = undefined;
  $("chosen").hidden = true;
  if (rom && !keep) play(rom.game, rom.title);
  else refresh();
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
$("keep").onclick = () => send(true);
$("once").onclick = () => send(false);
$("cancel").onclick = () => upload?.cancel();

// ---- Save code and controls --------------------------------------------------------------------

$("code").value = saveCode();
$("code").onfocus = (e) => e.target.select();
$("code-form").onsubmit = (e) => {
  e.preventDefault();
  try {
    setSaveCode($("code").value);
    $("code").value = saveCode();
    $("code-note").textContent = "Now using this code.";
    refresh();
  } catch (error) {
    $("code-note").textContent = error.message;
  }
};

let listening;
function showControls() {
  $("controls").replaceChildren(...Object.entries(CONTROLS).map(([name, control]) => {
    const change = (kind, what) => {
      const b = element("button", { textContent: describe(kind, binding(name, kind)), title: what, ariaLabel: `${control.label}, ${what}: ${describe(kind, binding(name, kind))}` });
      b.onclick = async () => {
        listening?.abort();
        const mine = (listening = new AbortController());
        b.textContent = "Press…";
        b.classList.add("waiting");
        $("controls-note").textContent = `Press a key or gamepad button for ${control.label}, or Escape to leave it.`;
        const input = await nextInput(mine.signal);
        if (input) bind(name, input.kind, input.value);
        if (listening === mine) {
          $("controls-note").textContent = "";
          showControls();
        }
      };
      return b;
    };
    return element("div", {}, element("span", { textContent: control.label }), change("key", "keyboard"), change("pad", "gamepad"));
  }));
}
$("controls-reset").onclick = () => {
  listening?.abort();
  resetControls();
  showControls();
};

// ---- Playing -----------------------------------------------------------------------------------

let playing; // { game, stream, input, lock }

function notice(text, ...buttons) {
  $("notice").replaceChildren(...(text ? [text] : []), ...(buttons.length ? [element("br"), ...buttons] : []));
}

function play(game, title) {
  if (playing) return;
  listening?.abort();
  $("home").hidden = true;
  $("play").hidden = false;
  $("status").textContent = "";
  const setTitle = (t) => ($("play-title").textContent = document.title = t);
  setTitle(title);
  $("audio").muted = false;
  $("sound").textContent = "Sound off";
  const stream = new Stream(game, $("video"), $("audio"), {
    title: setTitle,
    state(state, detail) {
      const leave = element("button", { textContent: "Back to the front page", onclick: stop });
      if (state === "connecting" && !$("notice").textContent) notice("Starting…");
      if (state === "reconnecting") notice(`${detail} Reconnecting…`, leave);
      if (state === "playing") notice("");
      if (state === "silent") notice("", element("button", { textContent: "Turn on the sound", onclick: () => { $("audio").play(); notice(""); } }));
      if (state === "over") notice(detail, leave);
      if (state === "lost") notice(`${detail} If this keeps happening, check that the server's streaming port (8065 unless you changed it) is open. The README explains.`,
        element("button", { textContent: "Try again", className: "primary", onclick: () => { notice(""); stream.retry(); } }), leave);
    },
    message({ is, detail }) {
      if (is === "saved" || is === "unsaved") {
        $("status").className = is;
        $("status").textContent = is === "saved" ? "Saved" : "Not saved";
        $("status").title = detail;
      } else {
        stream.stop(); // "moved" to another device, or "ended"
        $("menu").close();
        notice(detail, ...(is === "moved" ? [element("button", { textContent: "Play here instead", className: "primary", onclick: () => { stop(); play(game, title); } })] : []),
          element("button", { textContent: "Back to the front page", onclick: stop }));
      }
    },
  });
  const input = new Input($("stage"), $("touch"), (pads) => stream.sendInput(pads));
  playing = { game, stream, input };
  showTouch(matchMedia("(pointer: coarse)").matches);
  stream.start();
  $("stage").focus();
  keepAwake();
}

function stop() {
  if (!playing) return;
  playing.stream.stop();
  playing.input.stop();
  playing.lock?.release();
  playing = undefined;
  if (document.fullscreenElement) document.exitFullscreen();
  $("menu").close();
  notice("");
  $("play").hidden = true;
  $("home").hidden = false;
  document.title = "N64 in the browser";
  refresh();
}

async function keepAwake() {
  // Only on HTTPS pages. Elsewhere the video playing usually has the same effect.
  const lock = await navigator.wakeLock?.request("screen").catch(() => null);
  if (playing && lock) playing.lock = lock;
}

function showTouch(show) {
  $("touch").hidden = !show;
  $("touch-toggle").textContent = show ? "Hide touch buttons" : "Show touch buttons";
}

document.addEventListener("visibilitychange", () => {
  if (!playing) return;
  playing.input.release();
  if (document.hidden) playing.stream.pause(true);
  else if (!$("menu").open) playing.stream.pause(false);
  if (!document.hidden) keepAwake();
});
// Tells the server at once, rather than leaving it to notice.
window.addEventListener("pagehide", () => playing?.stream.pc?.close());
window.addEventListener("pageshow", (e) => e.persisted && playing && playing.stream.lost());

// ---- Menu --------------------------------------------------------------------------------------

function note(text, bad = false) {
  $("menu-note").textContent = text;
  $("menu-note").className = bad ? "problem" : "";
}

$("open-menu").onclick = async () => {
  const { stream, input } = playing;
  input.release();
  stream.pause(true);
  note("");
  $("connection").textContent = "";
  $("slots").replaceChildren();
  $("menu").showModal();
  showSlots();
  $("connection").textContent = await stream.describe().catch(() => "");
};
$("menu").onclose = () => {
  if (!playing) return;
  if (!document.hidden) playing.stream.pause(false);
  $("stage").focus();
};

const during = (action) => call("POST", `play/${playing.game}/${action}`);

async function showSlots() {
  let saves;
  try {
    saves = (await (await call("GET", "home")).json()).saves.filter((s) => s.game === playing?.game);
  } catch (e) {
    return note(e.message, true);
  }
  $("slots").replaceChildren(...SLOTS.map((slot) => {
    const saved = saves.find((s) => s.kind === "state" + slot);
    const act = (name, doing, run) => {
      const b = button(name, `state ${slot}`, async () => {
        for (const other of $("slots").querySelectorAll("button")) other.disabled = true;
        note(doing);
        try {
          await run();
        } catch (e) {
          note(e.message, true);
        }
        if ($("menu").open) showSlots();
      });
      return b;
    };
    const load = act("Load", "Loading…", async () => {
      await during(`load/state${slot}`);
      $("menu").close();
    });
    load.disabled = !saved;
    return row(`State ${slot}`, saved ? `${when(saved.updated)} · ${size(saved.size)}` : "Empty",
      act("Save", "Saving…", async () => {
        if (saved && !confirm(`Replace state ${slot} from ${when(saved.updated)}?`)) return note("");
        await during(`save/state${slot}`);
        note(`Saved state ${slot}.`);
      }), load);
  }));
}

$("fullscreen").onclick = () => {
  const stage = $("play");
  $("menu").close();
  if (document.fullscreenElement) document.exitFullscreen();
  else if (stage.requestFullscreen) stage.requestFullscreen().catch(() => {});
  else $("video").webkitEnterFullscreen?.(); // iPhones can only do this with the video itself
};
$("sound").onclick = () => {
  $("audio").muted = !$("audio").muted;
  $("sound").textContent = $("audio").muted ? "Sound on" : "Sound off";
};
$("touch-toggle").onclick = () => {
  showTouch($("touch").hidden);
  $("menu").close();
};
$("restart").onclick = async () => {
  if (!confirm("Restart the game from the title screen? Anything you haven't saved is lost.")) return;
  note("Restarting…");
  try {
    await during("restart");
    $("menu").close();
  } catch (e) {
    note(e.message, true);
  }
};
$("exit").onclick = async () => {
  note("Closing…");
  try {
    playing.stream.stopped = true; // the server hangs up first; that isn't a lost connection
    await during("exit");
    stop();
  } catch (e) {
    if (e.status === 410) return stop();
    playing.stream.stopped = false;
    note(e.message, true);
  }
};

showControls();
refresh();
