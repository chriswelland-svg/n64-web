// The connection to a running game: picture and sound come in, controller states go out.
import { call, ServerError } from "./api.js";

const GIVE_UP_AFTER = 45000;

export class Stream {
  /**
   * on.state gets "connecting", "playing" or "lost" with a message; on.message gets what the server
   * says about the game.
   */
  constructor(game, video, audio, on) {
    Object.assign(this, { game, video, audio, on, count: 0, stopped: false, attempt: 0 });
  }

  async connect() {
    const attempt = ++this.attempt;
    this.pc?.close();
    const pc = (this.pc = new RTCPeerConnection());
    const current = () => !this.stopped && attempt === this.attempt;
    this.input = pc.createDataChannel("input", { ordered: false, maxRetransmits: 0 });
    this.control = pc.createDataChannel("control");
    this.control.onopen = () => document.hidden && this.pause(true);
    this.control.onmessage = (e) => current() && this.on.message(JSON.parse(e.data));
    for (const kind of ["video", "audio"]) {
      const { receiver } = pc.addTransceiver(kind, { direction: "recvonly" });
      // Show pictures as they arrive. By default browsers hold some back to smooth things out.
      if ("jitterBufferTarget" in receiver) receiver.jitterBufferTarget = kind === "video" ? 0 : 20;
      else if ("playoutDelayHint" in receiver) receiver.playoutDelayHint = 0;
    }
    pc.ontrack = (e) => {
      const target = e.track.kind === "video" ? this.video : this.audio;
      target.srcObject = new MediaStream([e.track]);
      target.play().catch(() => e.track.kind === "audio" && current() && this.on.state("silent"));
    };
    pc.onconnectionstatechange = () => {
      if (!current()) return;
      clearTimeout(this.dropTimer);
      if (pc.connectionState === "connected") {
        this.lostAt = null;
        this.on.state("playing");
      } else if (pc.connectionState === "failed" || pc.connectionState === "closed") {
        this.lost();
      } else if (pc.connectionState === "disconnected") {
        this.dropTimer = setTimeout(() => current() && this.lost(), 2500);
      }
    };
    await pc.setLocalDescription(await pc.createOffer());
    const { answer, title } = await (await call("POST", `play/${this.game}`, pc.localDescription.sdp)).json();
    if (!current()) return pc.close();
    this.on.title(title);
    await pc.setRemoteDescription({ type: "answer", sdp: answer.replace(/(a=fmtp:111 .*)/, (line) => (/stereo=1/.test(line) ? line : line + ";stereo=1")) });
    // No route to the streaming port shows up as silence, so don't wait for the browser to give up.
    this.dropTimer = setTimeout(() => current() && pc.connectionState !== "connected" && this.lost("The page loads, but the video can't get through."), 12000);
  }

  /** Starts, or starts again after losing the connection, until it works or there's no point. */
  async start() {
    this.on.state("connecting");
    try {
      await this.connect();
    } catch (e) {
      if (this.stopped) return;
      if (e instanceof ServerError && e.status !== 409 && e.status !== 502) return this.on.state("over", e.message);
      this.lost(e.message);
    }
  }

  lost(reason = "The connection was lost.") {
    if (this.stopped) return;
    clearTimeout(this.dropTimer);
    this.attempt++; // stop listening to the old one
    this.pc?.close();
    this.lostAt ??= Date.now();
    if (Date.now() - this.lostAt > GIVE_UP_AFTER) return this.on.state("lost", reason);
    this.on.state("reconnecting", reason);
    setTimeout(() => !this.stopped && this.start(), 1500);
  }

  retry() {
    this.lostAt = null;
    this.start();
  }

  sendInput(pads) {
    if (this.input?.readyState !== "open" || this.input.bufferedAmount > 2000) return;
    const message = new Uint8Array(20);
    new DataView(message.buffer).setUint32(0, ++this.count, true);
    message.set(pads, 4);
    this.input.send(message);
  }

  pause(paused) {
    if (this.control?.readyState === "open") this.control.send(paused ? "pause" : "resume");
  }

  async describe() {
    const stats = await this.pc.getStats();
    let trip, fps, size, lost = 0, got = 0;
    for (const s of stats.values()) {
      if (s.type === "candidate-pair" && s.nominated) trip = s.currentRoundTripTime;
      if (s.type === "inbound-rtp" && s.kind === "video") {
        fps = s.framesPerSecond;
        size = `${s.frameWidth}×${s.frameHeight}`;
        lost = s.packetsLost;
        got = s.packetsReceived;
      }
    }
    return [size, trip !== undefined && `${Math.round(trip * 1000)} ms to the server and back`, got && `${((lost / (lost + got)) * 100).toFixed(1)}% of packets lost`]
      .filter(Boolean).join(" · ");
  }

  stop() {
    this.stopped = true;
    clearTimeout(this.dropTimer);
    this.pc?.close();
    this.video.srcObject = this.audio.srcObject = null;
  }
}
