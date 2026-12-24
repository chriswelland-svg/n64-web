// Turns keys, gamepads and touches into N64 controller states: 16 bytes, four per player.

const STORE = "n64-controls";

// bit: where the button goes in the state. key: a KeyboardEvent.code. pad: a gamepad button number,
// or an axis and direction such as "2+".
export const CONTROLS = {
  up: { label: "Stick up", key: "ArrowUp", pad: "1-" },
  down: { label: "Stick down", key: "ArrowDown", pad: "1+" },
  left: { label: "Stick left", key: "ArrowLeft", pad: "0-" },
  right: { label: "Stick right", key: "ArrowRight", pad: "0+" },
  a: { label: "A", bit: 0, key: "KeyX", pad: "0" },
  b: { label: "B", bit: 1, key: "KeyC", pad: "2" },
  z: { label: "Z", bit: 12, key: "KeyZ", pad: "6" },
  start: { label: "Start", bit: 3, key: "Enter", pad: "9" },
  l: { label: "L", bit: 2, key: "KeyA", pad: "4" },
  r: { label: "R", bit: 13, key: "KeyS", pad: "5" },
  cu: { label: "C up", bit: 9, key: "KeyI", pad: "3-" },
  cd: { label: "C down", bit: 8, key: "KeyK", pad: "3+" },
  cl: { label: "C left", bit: 10, key: "KeyJ", pad: "2-" },
  cr: { label: "C right", bit: 11, key: "KeyL", pad: "2+" },
  du: { label: "D-pad up", bit: 4, key: "KeyT", pad: "12" },
  dd: { label: "D-pad down", bit: 5, key: "KeyG", pad: "13" },
  dl: { label: "D-pad left", bit: 6, key: "KeyF", pad: "14" },
  dr: { label: "D-pad right", bit: 7, key: "KeyH", pad: "15" },
};
const STICK = ["up", "down", "left", "right"];

let changes = {};
try {
  changes = JSON.parse(localStorage.getItem(STORE)) ?? {};
} catch {
  // Unreadable settings: start from the defaults.
}

export const binding = (name, kind) => changes[name]?.[kind] ?? CONTROLS[name][kind];

export function bind(name, kind, value) {
  // One key, one job: whatever had it before gives it up.
  for (const other in CONTROLS) if (other !== name && binding(other, kind) === value) changes[other] = { ...changes[other], [kind]: "" };
  changes[name] = { ...changes[name], [kind]: value };
  localStorage.setItem(STORE, JSON.stringify(changes));
}

export function resetControls() {
  changes = {};
  localStorage.removeItem(STORE);
}

const AXES = { 0: "left stick ←→", 1: "left stick ↑↓", 2: "right stick ←→", 3: "right stick ↑↓" };
const PAD_NAMES = ["A / ✕", "B / ○", "X / □", "Y / △", "LB", "RB", "LT", "RT", "Select", "Start", "Left stick", "Right stick", "D-pad ↑", "D-pad ↓", "D-pad ←", "D-pad →"];

export function describe(kind, value) {
  if (!value) return "None";
  if (kind === "key") return value.replace(/^Key|^Digit/, "").replace(/^Arrow(.*)/, (_, d) => ({ Up: "↑", Down: "↓", Left: "←", Right: "→" })[d]);
  const axis = /^(\d+)([+-])$/.exec(value);
  if (axis) {
    const vertical = axis[1] % 2 === 1;
    const arrow = axis[2] === "+" ? (vertical ? "↓" : "→") : vertical ? "↑" : "←";
    return AXES[axis[1]] ? `${axis[1] < 2 ? "Left" : "Right"} stick ${arrow}` : `Axis ${axis[1]}${axis[2]}`;
  }
  return PAD_NAMES[value] ?? `Button ${value}`;
}

/** How far a gamepad's button or axis is pressed, 0 to 1. */
function pressed(pad, value) {
  const axis = /^(\d+)([+-])$/.exec(value);
  if (axis) return Math.max(0, (pad.axes[axis[1]] ?? 0) * (axis[2] === "+" ? 1 : -1));
  return value === "" ? 0 : pad.buttons[value]?.value ?? 0;
}

const connected = () => [...(navigator.getGamepads?.() ?? [])].filter((p) => p?.connected);

/** Resolves to the next key or gamepad input as { kind, value }, or null for Escape. */
export function nextInput(signal) {
  return new Promise((resolve) => {
    const resting = new Map(connected().map((p) => [p.index, [...p.axes]]));
    const finish = (result) => {
      clearInterval(timer);
      removeEventListener("keydown", onKey, true);
      resolve(result);
    };
    const onKey = (e) => {
      e.preventDefault();
      e.stopPropagation();
      finish(e.code === "Escape" ? null : { kind: "key", value: e.code });
    };
    const timer = setInterval(() => {
      for (const pad of connected()) {
        const button = pad.buttons.findIndex((b) => b.pressed);
        if (button >= 0) return finish({ kind: "pad", value: String(button) });
        const rest = resting.get(pad.index) ?? pad.axes;
        // Compared with where it was: some triggers rest at -1.
        const axis = pad.axes.findIndex((v, i) => Math.abs(v - rest[i]) > 0.6);
        if (axis >= 0) return finish({ kind: "pad", value: axis + (pad.axes[axis] > rest[axis] ? "+" : "-") });
      }
    }, 30);
    addEventListener("keydown", onKey, true);
    signal.addEventListener("abort", () => finish(null));
  });
}

const DEAD = 0.12;

export class Input {
  /** send gets a new Uint8Array whenever something changed, and ten times a second regardless. */
  constructor(stage, touch, send) {
    Object.assign(this, { touch, send, keys: new Set(), touches: new Map(), stick: [0, 0] });
    this.abort = new AbortController();
    const on = (target, type, run) => target.addEventListener(type, run, { signal: this.abort.signal });
    on(window, "keydown", (e) => {
      if (document.querySelector("dialog[open]") || e.ctrlKey || e.metaKey || e.altKey) return;
      if (!Object.keys(CONTROLS).some((name) => binding(name, "key") === e.code)) return;
      e.preventDefault();
      this.keys.add(e.code);
      this.update();
    });
    on(window, "keyup", (e) => {
      this.keys.delete(e.code);
      this.update();
    });
    on(window, "blur", () => this.release());
    this.buildTouch(on);
    this.last = "";
    this.sentAt = 0;
    this.timer = setInterval(() => this.update(), 8);
  }

  release() {
    this.keys.clear();
    this.touches.clear();
    this.stick = [0, 0];
    for (const e of this.touch.querySelectorAll(".on")) e.classList.remove("on");
    const knob = this.touch.querySelector(".stick i");
    if (knob) knob.style.transform = "";
    this.update();
  }

  stop() {
    this.abort.abort();
    clearInterval(this.timer);
    this.touch.replaceChildren();
  }

  update() {
    const held = new Set(this.keys);
    const touched = new Set([...this.touches.values()].flat());
    const state = new DataView(new ArrayBuffer(16));
    const pads = connected();
    for (let player = 0; player < 4; player++) {
      const pad = pads[player];
      let buttons = 0;
      const direction = {};
      for (const [name, control] of Object.entries(CONTROLS)) {
        let amount = pad ? pressed(pad, binding(name, "pad")) : 0;
        // The first player can use anything; the others have gamepads.
        if (player === 0 && (held.has(binding(name, "key")) || touched.has(name))) amount = 1;
        if (STICK.includes(name)) direction[name] = amount;
        else if (amount > 0.4) buttons |= 1 << control.bit;
      }
      let x = direction.right - direction.left;
      let y = direction.down - direction.up;
      if (player === 0 && (this.stick[0] || this.stick[1])) [x, y] = this.stick;
      const far = Math.hypot(x, y);
      if (far < DEAD) x = y = 0;
      else if (far > 1) (x /= far), (y /= far);
      state.setUint16(player * 4, buttons, true);
      state.setInt8(player * 4 + 2, Math.round(x * 127));
      state.setInt8(player * 4 + 3, Math.round(y * 127));
    }
    const bytes = new Uint8Array(state.buffer);
    const now = performance.now();
    if (String(bytes) === this.last && now - this.sentAt < 100) return;
    this.last = String(bytes);
    this.sentAt = now;
    this.send(bytes);
  }

  buildTouch(on) {
    const button = (name, text, look) => {
      const e = document.createElement("div");
      e.className = `${name} ${look}`;
      e.textContent = text;
      const set = (id, down) => {
        if (down) this.touches.set(id, [name]);
        else this.touches.delete(id);
        e.classList.toggle("on", down);
        this.update();
      };
      on(e, "pointerdown", (p) => {
        e.setPointerCapture(p.pointerId);
        set(p.pointerId, true);
        navigator.vibrate?.(8);
      });
      for (const type of ["pointerup", "pointercancel"]) on(e, type, (p) => set(p.pointerId, false));
      return e;
    };
    const area = (name, move, end) => {
      const e = document.createElement("div");
      e.className = name;
      let finger = null;
      const track = (p) => {
        if (p.pointerId !== finger) return;
        const box = e.getBoundingClientRect();
        move(((p.clientX - box.left) / box.width) * 2 - 1, ((p.clientY - box.top) / box.height) * 2 - 1, p.pointerId);
        this.update();
      };
      on(e, "pointerdown", (p) => {
        if (finger !== null) return;
        finger = p.pointerId;
        e.setPointerCapture(finger);
        track(p);
      });
      on(e, "pointermove", track);
      for (const type of ["pointerup", "pointercancel"]) {
        on(e, type, (p) => {
          if (p.pointerId !== finger) return;
          finger = null;
          end(p.pointerId);
          this.update();
        });
      }
      return e;
    };
    const knob = document.createElement("i");
    const stick = area("stick", (x, y) => {
      const far = Math.max(1, Math.hypot(x, y) / 0.7);
      this.stick = [x / 0.7 / far, y / 0.7 / far];
      knob.style.transform = `translate(${this.stick[0] * 2.4}rem, ${this.stick[1] * 2.4}rem)`;
    }, () => {
      this.stick = [0, 0];
      knob.style.transform = "";
    });
    stick.append(knob);
    const dpad = area("dpad", (x, y, id) => {
      const names = [];
      if (x < -0.3) names.push("dl");
      if (x > 0.3) names.push("dr");
      if (y < -0.3) names.push("du");
      if (y > 0.3) names.push("dd");
      this.touches.set(id, names);
    }, (id) => this.touches.delete(id));
    this.touch.replaceChildren(
      stick, dpad, button("a", "A", "round"), button("b", "B", "round"),
      button("cu", "C↑", "small"), button("cd", "C↓", "small"), button("cl", "C←", "small"), button("cr", "C→", "small"),
      button("start", "START", "bar"), button("l", "L", "bar"), button("r", "R", "bar"), button("z", "Z", "bar"),
    );
  }
}
