// Plays the test ROM in a real browser: node test/play.js http://<address>:8064
// Reads the picture back from the video, so it checks the whole way there and back.
const path = require("path");
const { chromium } = require("playwright");

const base = process.argv[2] ?? "http://localhost:8064";
const rom = path.join(__dirname, "rom/test.z64");
let failed = 0;
const check = (name, ok, got) => {
  console.log(ok ? "PASS" : "FAIL", name, ok ? "" : JSON.stringify(got));
  if (!ok) failed++;
};

/** The background colour, the number of saves (yellow blocks) and where the white square is. */
const look = (page) => page.evaluate(() => {
  const c = new OffscreenCanvas(320, 240).getContext("2d");
  c.drawImage(document.querySelector("#video"), 0, 0, 320, 240);
  const at = (x, y) => c.getImageData(x, y, 1, 1).data;
  const [r, g] = at(40, 200);
  let saves = 0;
  for (let i = 0; i < 14; i++) if (at(26 + i * 20, 26)[0] > 180 && at(26 + i * 20, 26)[2] < 90) saves++;
  let sum = 0, n = 0;
  const d = c.getImageData(0, 40, 320, 200).data;
  for (let i = 0; i < d.length; i += 4) if (d[i] > 200 && d[i + 1] > 200 && d[i + 2] > 200) (sum += (i / 4) % 320), n++;
  return { back: r > 200 && g > 200 ? "white" : r > 150 ? "red" : g > 150 ? "green" : "blue", saves, x: sum / n };
});

async function hold(page, key) {
  await page.keyboard.down(key);
  await page.waitForTimeout(400);
  const seen = await look(page);
  await page.keyboard.up(key);
  await page.waitForTimeout(400);
  return seen;
}

const running = async (page) => {
  await page.waitForFunction(() => document.querySelector("#video").currentTime > 0 && !document.querySelector("#notice").textContent, null, { timeout: 25000 });
  await page.waitForTimeout(1000);
};
const close = async (page) => {
  await page.click("#open-menu");
  await page.click("#exit");
  await page.waitForSelector("#home:not([hidden])");
};

(async () => {
  const browser = await chromium.launch();
  const code = "test-" + Date.now();
  const open = async () => {
    const page = await (await browser.newContext()).newPage();
    page.on("dialog", (d) => d.accept());
    await page.goto(base);
    await page.fill("#code", code);
    await page.click("#code-form button");
    return page;
  };
  const first = await open();
  await first.setInputFiles("#file", rom);
  await first.click("#once");
  await running(first);
  let seen;
  check("A", (seen = await hold(first, "x")).back === "red", seen);
  check("B", (seen = await hold(first, "c")).back === "green", seen);
  check("stick", (seen = await hold(first, "ArrowRight")).x > 200, seen);
  await hold(first, "z");
  check("the game saves", (seen = await look(first)).saves === 1, seen);

  const second = await open();
  await second.click("#running-list button");
  await running(second);
  check("carries on on another device", (seen = await look(second)).saves === 1, seen);
  await close(second);

  await second.setInputFiles("#file", rom);
  await second.click("#once");
  await running(second);
  check("the save is there next time", (seen = await look(second)).saves === 1, seen);
  await second.click("#open-menu");
  await second.click('[aria-label="Save: state 1"]');
  await second.waitForFunction(() => /Saved/.test(document.querySelector("#menu-note").textContent));
  await second.keyboard.press("Escape");
  await second.waitForTimeout(400);
  await hold(second, "z");
  await second.click("#open-menu");
  await second.click('[aria-label="Load: state 1"]');
  await second.waitForTimeout(1200);
  check("a save state goes back", (seen = await look(second)).saves === 1, seen);
  await close(second);
  await second.click('[aria-label^="Delete: saves of"]');
  await browser.close();
  process.exit(failed ? 1 : 0);
})().catch((e) => {
  console.error(e.message);
  process.exit(1);
});
