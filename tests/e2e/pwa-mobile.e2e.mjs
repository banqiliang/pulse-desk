import { execFileSync, spawn } from "node:child_process";
import fs from "node:fs";
import http from "node:http";
import os from "node:os";
import path from "node:path";
import { chromium } from "playwright-core";
import AxeBuilder from "@axe-core/playwright";

const ROOT = path.resolve(import.meta.dirname, "../..");
const TMP = fs.mkdtempSync(path.join(os.tmpdir(), "pulsedesk-pwa-e2e-"));
const DATA_DIR = path.join(TMP, "cn-data");
const CLOUD_DATA = path.join(TMP, "cloud-data");
const HOST_ROOT = path.join(TMP, "host-root");
const BIN_DIR = path.join(TMP, "bin");
fs.mkdirSync(DATA_DIR, { recursive: true });
fs.mkdirSync(CLOUD_DATA, { recursive: true });
fs.mkdirSync(HOST_ROOT, { recursive: true });
fs.mkdirSync(BIN_DIR, { recursive: true });
fs.writeFileSync(path.join(HOST_ROOT, "from-pc.txt"), "PC_HOST_FILE_OK\n", "utf8");

const procs = [];
let browser = null;

function track(name, child) {
  child._name = name;
  procs.push(child);
  return child;
}

function waitForLine(child, regex, timeoutMs = 10000) {
  return new Promise((resolve, reject) => {
    let acc = "";
    const timer = setTimeout(() => reject(new Error(`Timeout waiting for ${regex} on ${child._name}:\n${acc}`)), timeoutMs);
    const onData = (d) => {
      acc += d.toString("utf8");
      const m = acc.match(regex);
      if (m) {
        clearTimeout(timer);
        resolve({ match: m, output: acc });
      }
    };
    child.stdout.on("data", onData);
    child.stderr.on("data", onData);
    child.once("exit", (code) => {
      clearTimeout(timer);
      reject(new Error(`${child._name} exited (${code}):\n${acc}`));
    });
  });
}

function assert(cond, msg) {
  if (!cond) throw new Error(`PWA E2E ASSERTION FAILED: ${msg}`);
}

async function cleanup() {
  if (browser) {
    try { await browser.close(); } catch (_) {}
  }
  for (const p of procs.reverse()) {
    try { p.kill("SIGTERM"); } catch (_) {}
  }
  await new Promise((r) => setTimeout(r, 250));
  for (const p of procs) {
    try { p.kill("SIGKILL"); } catch (_) {}
  }
  fs.rmSync(TMP, { recursive: true, force: true });
}

async function main() {
  const consoleErrors = [];
  const pageErrors = [];
  try {
    console.log("[pwa-e2e] building server + desktop binaries...");
    for (const [pkg, out] of [
      ["./cmd/hbbs", "hbbs"],
      ["./cmd/hbbr", "hbbr"],
      ["./cmd/cloudserver", "cloud"],
      ["./cmd/pulsedesk-utils", "utils"],
      ["./cmd/pulsedesk", "pulsedesk"],
    ]) {
      execFileSync("go", ["build", "-o", path.join(BIN_DIR, out), pkg], { cwd: ROOT, stdio: "inherit" });
    }

    execFileSync(path.join(BIN_DIR, "utils"), ["genkey", "-data", DATA_DIR], { stdio: "inherit" });
    const cnPub = fs.readFileSync(path.join(DATA_DIR, "id_ed25519.pub"), "utf8").trim();

    // Start Mainland hbbs (32116) + hbbr (32117)
    const hbbs = track("hbbs", spawn(path.join(BIN_DIR, "hbbs"), ["-p", "32116", "-k", "_", "-data", DATA_DIR, "-admin", ""]));
    await waitForLine(hbbs, /\[hbbs\] started/);
    const hbbr = track("hbbr", spawn(path.join(BIN_DIR, "hbbr"), ["-p", "32117", "-k", "_", "-data", DATA_DIR]));
    await waitForLine(hbbr, /\[hbbr\] blind relay started/);

    // Start Overseas CloudServer (38080) with pinned Mainland bridge!
    const cloud = track("cloud", spawn(path.join(BIN_DIR, "cloud"), [
      "-b", "127.0.0.1",
      "-p", "38080",
      "-data", CLOUD_DATA,
      "-cn-hbbs", "127.0.0.1:32116",
      "-cn-hbbr", "127.0.0.1:32117",
      "-cn-key", cnPub,
    ]));
    await waitForLine(cloud, /\[pulsedesk-cloud\] listening on/);

    // Start Xvfb :98 + Mainland PC Host + PC Controller
    track("xvfb", spawn("Xvfb", [":98", "-screen", "0", "1024x768x24", "-nolisten", "tcp"]));
    await new Promise((r) => setTimeout(r, 700));

    const pcHost = track("pcHost", spawn(path.join(BIN_DIR, "pulsedesk"), [
      "--region", "cn",
      "--cn-server", "127.0.0.1:32116",
      "--cn-relay", "127.0.0.1:32117",
      "--cn-key", cnPub,
      "--root", HOST_ROOT,
      "--direct-port", "0",
      "--allow-terminal",
      "--ephemeral",
      "--no-browser",
    ], { env: { ...process.env, DISPLAY: ":98" } }));
    const pcStart = await waitForLine(pcHost, /本地控制台:\s*(http:\/\/127\.0\.0\.1:\d+\/#token=[a-f0-9]+)/);
    const pcURL = pcStart.match[1];

    const execPath = fs.existsSync("/usr/bin/google-chrome") ? "/usr/bin/google-chrome" : undefined;
    browser = await chromium.launch({
      headless: true,
      executablePath: execPath,
      args: ["--no-sandbox", "--disable-setuid-sandbox", "--disable-dev-shm-usage"],
    });

    const pcCtx = await browser.newContext({ viewport: { width: 1280, height: 800 } });
    const mobileCtx = await browser.newContext({
      viewport: { width: 390, height: 844 },
      deviceScaleFactor: 2,
      isMobile: true,
      hasTouch: true,
      userAgent: "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1",
    });

    const pcPage = await pcCtx.newPage();
    const mobilePage = await mobileCtx.newPage();

    for (const [lbl, p] of [["pc", pcPage], ["iphone-pwa", mobilePage]]) {
      p.on("console", (m) => { if (m.type() === "error") consoleErrors.push(`[${lbl}] ${m.text()}`); });
      p.on("pageerror", (e) => pageErrors.push(`[${lbl}] ${e.message}`));
    }

    await pcPage.goto(pcURL, { waitUntil: "networkidle" });
    await pcPage.waitForFunction(() => document.getElementById("vps-badge")?.textContent?.includes("已连接"), { timeout: 8000 });
    const pcID = (await pcPage.textContent("#my-id-btn")).replace(/\s+/g, "");
    const pcPass = (await pcPage.textContent("#my-temp-pass")).trim();

    // Open Mobile PWA at root URL (testing Accept: text/html root content negotiation!)
    await mobilePage.goto("http://127.0.0.1:38080/", { waitUntil: "networkidle" });
    await mobilePage.waitForFunction(() => {
      const t = document.getElementById("node-badge")?.textContent || "";
      return t.includes("海外 + 大陆双区互通");
    }, { timeout: 10000 });
    console.log("[pwa-e2e] Mobile PWA connected to BOTH Global WSS and pinned Mainland VPS bridge!");

    // Axe accessibility audit across Mobile PWA tabs on 390x844 iPhone viewport!
    for (const tabId of ["#nav-host", "#nav-install", "#nav-control"]) {
      await mobilePage.tap(tabId);
      const axe = await new AxeBuilder({ page: mobilePage }).analyze();
      const bad = axe.violations.filter((v) => v.impact === "critical" || v.impact === "serious");
      assert(bad.length === 0, `mobile PWA axe violations on ${tabId}: ${JSON.stringify(bad.map((v) => v.id))}`);
    }

    // Read Mobile PWA's own 9-digit Web Host ID & Temp Pass
    await mobilePage.tap("#nav-host");
    const pwaHostID = (await mobilePage.textContent("#pwa-my-id")).replace(/\s+/g, "");
    const pwaHostPass = (await mobilePage.textContent("#pwa-my-pass")).trim();
    assert(pwaHostID.length === 9, `expected 9-digit PWA ID, got ${pwaHostID}`);
    console.log(`[pwa-e2e] Mobile PWA Host ID=${pwaHostID} pass=${pwaHostPass}`);

    // DIRECTION A: iPhone PWA controls Mainland PC Host across WebCrypto E2EE!
    await mobilePage.tap("#nav-control");
    await mobilePage.fill("#pwa-target-id", pcID);
    await mobilePage.fill("#pwa-target-pass", pcPass);
    await mobilePage.tap("#btn-pwa-connect");

    await mobilePage.waitForSelector("#session-view:not(.hidden)", { timeout: 10000 });
    await mobilePage.waitForFunction(() => {
      const c = document.getElementById("remote-canvas");
      const f = document.getElementById("sess-fps")?.textContent || "";
      return c && c.width === 1024 && c.height === 768 && f.includes("1024×768");
    }, { timeout: 10000 });
    console.log("[pwa-e2e] Direction A: iPhone PWA -> Mainland PC 1024x768 WebCrypto E2EE screen verified!");

    // Switch touch mode to virtual trackpad cursor and verify cursor visible
    await mobilePage.tap("#btn-touch-mode");
    await mobilePage.waitForSelector("#virtual-cursor:not(.hidden)", { timeout: 4000 });

    // Open mobile File Manager sheet and verify from-pc.txt listed
    await mobilePage.tap("#btn-sheet-files");
    await mobilePage.waitForFunction(() => document.getElementById("pwa-fs-list")?.textContent?.includes("from-pc.txt"), { timeout: 6000 });

    // Open mobile Terminal sheet and run command
    await mobilePage.tap("#btn-sheet-term");
    await mobilePage.fill("#pwa-term-in", "echo PWA_WEBCRYPTO_E2EE_OK");
    await mobilePage.tap('#pwa-term-form button[type="submit"]');
    await mobilePage.waitForFunction(() => document.getElementById("pwa-term-out")?.textContent?.includes("PWA_WEBCRYPTO_E2EE_OK"), { timeout: 6000 });
    console.log("[pwa-e2e] Direction A: iPhone PWA E2EE File Manager & Remote Terminal verified!");

    await mobilePage.tap("#btn-sess-close");
    await mobilePage.waitForSelector("#home-shell:not(.hidden)", { timeout: 5000 });

    // DIRECTION B (BIDIRECTIONAL!): Mainland PC controls Mobile PWA Host!
    await pcPage.fill("#target-id", pwaHostID);
    await pcPage.fill("#target-pass", pwaHostPass);
    await pcPage.check("#chk-force-relay");
    await pcPage.click("#btn-connect");

    await pcPage.waitForSelector("#session-view:not(.hidden)", { timeout: 10000 });
    await pcPage.waitForFunction(() => {
      const c = document.getElementById("remote-canvas");
      const s = document.getElementById("stream-stats")?.textContent || "";
      return c && c.width === 960 && c.height === 540 && s.includes("960×540");
    }, { timeout: 10000 });
    console.log("[pwa-e2e] Direction B: PC -> Mobile PWA Host 960x540 live screen stream verified!");

    // Open File Manager on PC and verify Mobile PWA virtual file sandbox!
    await pcPage.click('[data-drawer="files"]');
    await pcPage.waitForFunction(() => document.getElementById("fs-tbody")?.textContent?.includes("README-PulseDesk-PWA.txt"), { timeout: 6000 });
    console.log("[pwa-e2e] Direction B: PC -> Mobile PWA Host bidirectional file sandbox verified!");

    await pcPage.click("#btn-disconnect");

    assert(consoleErrors.length === 0, `consoleErrors: ${consoleErrors.join("; ")}`);
    assert(pageErrors.length === 0, `pageErrors: ${pageErrors.join("; ")}`);
    console.log("\n=== BIDIRECTIONAL MOBILE WEBCRYPTO PWA E2E PASSED (0 errors, 0 critical/serious axe violations) ===");
  } finally {
    await cleanup();
  }
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
});
