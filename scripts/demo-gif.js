// Records docs/img/demo.gif: the order book page while loadgen trades.
//
//   node scripts/demo-gif.js [OUT.gif]
//
// Needs Go, Node with the playwright package and its Chromium, and ffmpeg
// (or FFMPEG=path). It starts a fresh engine on a free port and loadgen,
// captures PNG frames of the page, and encodes them with one palette:
// frames from a video recording carry compression noise that makes the
// GIF several times larger.
"use strict";
const { chromium } = require("playwright");
const { execFileSync, spawn } = require("child_process");
const fs = require("fs");
const os = require("os");
const path = require("path");

const out = process.argv[2] || path.join("docs", "img", "demo.gif");
const ffmpeg = process.env.FFMPEG || "ffmpeg";
const size = { width: 800, height: 840 };
const seconds = 8, fps = 10;

const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "demo-gif-"));
const exe = name => path.join(tmp, name + (process.platform === "win32" ? ".exe" : ""));
const sleep = ms => new Promise(r => setTimeout(r, ms));

async function main() {
  let engine, loadgen, browser;
  try {
    execFileSync("go", ["build", "-o", tmp, "./cmd/engine", "./cmd/loadgen"], { stdio: "inherit" });
    const keys = path.join(tmp, "keys"), key = path.join(tmp, "key");
    execFileSync(exe("engine"), ["keygen", "-keys", keys, "1", key], { stdio: "inherit" });
    engine = spawn(exe("engine"), ["-addr", "127.0.0.1:0", "-data", path.join(tmp, "data"), "-symbols", "BTC-USD", "-keys", keys, "-allow-self-trade"],
      { stdio: ["ignore", "pipe", "ignore"] });
    const addr = await listening(engine);
    browser = await chromium.launch();
    loadgen = spawn(exe("loadgen"), ["-addr", addr, "-key-file", key, "-rate", "2000", "-warmup", "0s", "-duration", "10m"], { stdio: "ignore" });
    const page = await browser.newPage({ viewport: size, deviceScaleFactor: 1, colorScheme: "dark" });
    await page.goto(`http://${addr}/`);
    await page.waitForFunction(() => document.getElementById("status").dataset.state === "live");
    await sleep(3000); // let the book fill, so the first frame, shown to readers who stop motion, is a full book

    const frames = path.join(tmp, "frames");
    fs.mkdirSync(frames);
    const list = ["ffconcat version 1.0"];
    let prev, file;
    for (let i = 0, end = Date.now() + seconds * 1000; Date.now() < end; i++) {
      const t = Date.now();
      if (file) list.push(`duration ${((t - prev) / 1000).toFixed(3)}`);
      file = `f${String(i).padStart(5, "0")}.png`;
      await page.screenshot({ path: path.join(frames, file) });
      list.push(`file ${file}`);
      prev = t;
    }
    list.push("duration 0.1", `file ${file}`); // the last frame needs a duration of its own
    fs.writeFileSync(path.join(frames, "list.txt"), list.join("\n") + "\n");

    execFileSync(ffmpeg, [
      "-y", "-loglevel", "error", "-f", "concat", "-i", path.join(frames, "list.txt"),
      "-filter_complex", `fps=${fps},split[a][b];[a]palettegen=stats_mode=diff[p];[b][p]paletteuse=dither=none:diff_mode=rectangle`,
      "-loop", "0", out,
    ], { stdio: "inherit" });
    const mb = fs.statSync(out).size / 1e6;
    console.log(`${out}: ${mb.toFixed(2)} MB${mb > 3 ? " (over 3 MB: shorten it or lower the rate)" : ""}`);
  } finally {
    await browser?.close();
    await stop(loadgen);
    await stop(engine);
    fs.rmSync(tmp, { recursive: true, force: true });
  }
}

// stop ends a child process and waits for it to exit, up to 5 s.
async function stop(child) {
  if (!child || child.exitCode !== null || child.signalCode !== null) return;
  const exited = new Promise(resolve => child.once("exit", resolve));
  child.kill();
  await Promise.race([exited, sleep(5000)]);
}

// listening returns the address the engine serves on, from the line it
// writes once it has bound its port.
function listening(engine) {
  return new Promise((resolve, reject) => {
    engine.stdout.once("data", d => resolve(String(d).trim().replace(/^listening on /, "")));
    engine.once("exit", code => reject(new Error(`the engine exited with ${code}`)));
  });
}

main().catch(err => {
  console.error(err);
  process.exitCode = 1;
});
