import { execFileSync, spawn } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import http from "node:http";
import os from "node:os";
import path from "node:path";
import { chromium } from "playwright-core";
import AxeBuilder from "@axe-core/playwright";

const ROOT = path.resolve(import.meta.dirname, "../..");
const DIST = path.join(ROOT, "dist");
const TMP = fs.mkdtempSync(path.join(os.tmpdir(), "pulsedesk-e2e-"));
const SERVER_DIR = path.join(TMP, "server");
const CLIENT_DIR = path.join(TMP, "client");
const DATA_DIR = path.join(TMP, "data");
const HOST_ROOT = path.join(TMP, "host-root");
fs.mkdirSync(SERVER_DIR, { recursive: true });
fs.mkdirSync(CLIENT_DIR, { recursive: true });
fs.mkdirSync(DATA_DIR, { recursive: true });
fs.mkdirSync(HOST_ROOT, { recursive: true });
fs.writeFileSync(path.join(HOST_ROOT, "hello.txt"), "INIT_REMOTE_CONTENT_2026\n", "utf8");

const procs = [];
let browser = null;
let backendSrv = null;

function track(name, child) {
  child._name = name;
  procs.push(child);
  return child;
}

function waitForLine(child, regex, timeoutMs = 10000) {
  return new Promise((resolve, reject) => {
    let acc = "";
    const timer = setTimeout(() => {
      reject(new Error(`Timeout waiting for ${regex} on ${child._name}. Output:\n${acc}`));
    }, timeoutMs);
    const onData = (chunk) => {
      const s = chunk.toString("utf8");
      acc += s;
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
      reject(new Error(`${child._name} exited early with code ${code}. Output:\n${acc}`));
    });
  });
}

async function cleanup() {
  if (browser) {
    try { await browser.close(); } catch (_) {}
  }
  if (backendSrv) {
    try { backendSrv.close(); } catch (_) {}
  }
  for (const p of procs.reverse()) {
    try { p.kill("SIGTERM"); } catch (_) {}
  }
  await new Promise((r) => setTimeout(r, 300));
  for (const p of procs) {
    try { p.kill("SIGKILL"); } catch (_) {}
  }
  fs.rmSync(TMP, { recursive: true, force: true });
}

function httpGet(url) {
  return new Promise((resolve, reject) => {
    http.get(url, (res) => {
      let body = "";
      res.on("data", (d) => (body += d.toString("utf8")));
      res.on("end", () => resolve({ status: res.statusCode, body }));
    }).on("error", reject);
  });
}

function assert(cond, msg) {
  if (!cond) throw new Error(`ASSERTION FAILED: ${msg}`);
}

async function main() {
  const consoleErrors = [];
  const pageErrors = [];

  try {
    // 1. Unpack REAL release tarballs
    console.log("[e2e] unpacking real release tarballs...");
    execFileSync("tar", ["-xzf", path.join(DIST, "pulsedesk-server-linux-amd64.tar.gz"), "-C", SERVER_DIR]);
    execFileSync("tar", ["-xzf", path.join(DIST, "PulseDesk-Linux-x64.tar.gz"), "-C", CLIENT_DIR]);

    const hbbsBin = path.join(SERVER_DIR, "pulsedesk-hbbs");
    const hbbrBin = path.join(SERVER_DIR, "pulsedesk-hbbr");
    const cloudBin = path.join(SERVER_DIR, "pulsedesk-cloud");
    const utilsBin = path.join(SERVER_DIR, "pulsedesk-utils");
    const clientBin = path.join(CLIENT_DIR, "pulsedesk");

    // 2. Generate real Mainland VPS Ed25519 key pair
    execFileSync(utilsBin, ["genkey", "-data", DATA_DIR], { stdio: "inherit" });
    const serverPubKey = fs.readFileSync(path.join(DATA_DIR, "id_ed25519.pub"), "utf8").trim();
    assert(serverPubKey.length > 30, "serverPubKey invalid");

    // 3. Start real Mainland VPS hbbs & hbbr + Overseas Google Cloud pulsedesk-cloud
    console.log("[e2e] launching real Mainland hbbs + hbbr AND Overseas pulsedesk-cloud...");
    const hbbs = track("hbbs", spawn(hbbsBin, ["-k", "_", "-data", DATA_DIR, "-admin", "127.0.0.1:21114"]));
    await waitForLine(hbbs, /\[hbbs\] started/);
    const hbbr = track("hbbr", spawn(hbbrBin, ["-k", "_", "-data", DATA_DIR]));
    await waitForLine(hbbr, /\[hbbr\] blind relay started/);

    const cloud = track("cloud", spawn(cloudBin, ["-b", "127.0.0.1", "-p", "28080", "-data", path.join(TMP, "cloud-data"), "-region", "global"]));
    await waitForLine(cloud, /\[pulsedesk-cloud\] listening on/);

    // 4. Run pulsedesk-utils doctor against BOTH Mainland TCP/UDP server AND Overseas HTTP/WS server
    const doctorVPS = execFileSync(utilsBin, ["doctor", "127.0.0.1"], { encoding: "utf8" });
    console.log(doctorVPS.trim());
    assert(doctorVPS.includes("ALL CHECKS PASSED"), "VPS doctor failed");

    const doctorCloud = execFileSync(utilsBin, ["doctor", "http://127.0.0.1:28080"], { encoding: "utf8" });
    console.log(doctorCloud.trim());
    assert(doctorCloud.includes("ALL CHECKS PASSED"), "Cloud doctor failed");

    // 5. Start Xvfb :97 so host captures a REAL X11 desktop (1024x768)
    console.log("[e2e] launching Xvfb :97...");
    const xvfb = track("xvfb", spawn("Xvfb", [":97", "-screen", "0", "1024x768x24", "-nolisten", "tcp"]));
    await new Promise((r) => setTimeout(r, 800));
    try { execFileSync("xsetroot", ["-display", ":97", "-solid", "#124e52"]); } catch (_) {}

    // Local HTTP backend server to verify E2EE TCP port tunnel
    backendSrv = http.createServer((req, res) => {
      res.writeHead(200, { "Content-Type": "text/plain" });
      res.end("E2EE_TUNNEL_REAL_BINARY_OK");
    });
    await new Promise((r) => backendSrv.listen(0, "127.0.0.1", r));
    const backendPort = backendSrv.address().port;

    // 6. Start real Overseas Host pulsedesk (--region auto + non-Mainland IP -> auto-routes to pulsedesk-cloud + CN standby!)
    console.log("[e2e] launching real Overseas host pulsedesk (auto -> Google Cloud node)...");
    const hostProc = track("host", spawn(clientBin, [
      "--region", "auto",
      "--cn-server", "127.0.0.1:21116",
      "--cn-relay", "127.0.0.1:21117",
      "--cn-key", serverPubKey,
      "--global-server", "http://127.0.0.1:28080",
      "--root", HOST_ROOT,
      "--direct-port", "0",
      "--allow-terminal",
      "--allow-tunnel",
      "--ephemeral",
      "--no-browser",
    ], { env: { ...process.env, DISPLAY: ":97", PULSEDESK_FORCE_GEO_IP: "136.119.14.4" } }));
    const hostStart = await waitForLine(hostProc, /本地控制台:\s*(http:\/\/127\.0\.0\.1:\d+\/#token=[a-f0-9]+)/);
    const hostURL = hostStart.match[1];
    await new Promise((r) => setTimeout(r, 500));

    // 7. Start real Mainland Controller pulsedesk (--region auto + Mainland IP -> auto-routes to Mainland VPS!)
    console.log("[e2e] launching real Mainland controller pulsedesk (auto -> Mainland VPS node)...");
    const ctrlProc = track("controller", spawn(clientBin, [
      "--region", "auto",
      "--cn-server", "127.0.0.1:21116",
      "--cn-relay", "127.0.0.1:21117",
      "--cn-key", serverPubKey,
      "--global-server", "http://127.0.0.1:28080",
      "--direct-port", "0",
      "--ephemeral",
      "--no-browser",
    ], { env: { ...process.env, PULSEDESK_FORCE_GEO_IP: "1.15.248.178" } }));
    const ctrlStart = await waitForLine(ctrlProc, /本地控制台:\s*(http:\/\/127\.0\.0\.1:\d+\/#token=[a-f0-9]+)/);
    const ctrlURL = ctrlStart.match[1];

    // 8. Launch Playwright Chromium
    const execPath = fs.existsSync("/usr/bin/google-chrome") ? "/usr/bin/google-chrome" : undefined;
    browser = await chromium.launch({
      headless: true,
      executablePath: execPath,
      args: ["--no-sandbox", "--disable-setuid-sandbox", "--disable-dev-shm-usage"],
    });

    const hostCtx = await browser.newContext({ viewport: { width: 1280, height: 820 } });
    const ctrlCtx = await browser.newContext({ viewport: { width: 1280, height: 820 } });
    const hostPage = await hostCtx.newPage();
    const ctrlPage = await ctrlCtx.newPage();

    for (const [label, p] of [["host", hostPage], ["ctrl", ctrlPage]]) {
      p.on("console", (m) => { if (m.type() === "error") consoleErrors.push(`[${label}] ${m.text()}`); });
      p.on("pageerror", (e) => pageErrors.push(`[${label}] ${e.message}`));
    }

    await hostPage.goto(hostURL, { waitUntil: "networkidle" });
    await ctrlPage.goto(ctrlURL, { waitUntil: "networkidle" });

    // Wait for Overseas Host -> 海外节点 (Google) + 跨区互通, and Mainland Controller -> 大陆节点 (VPS)
    await hostPage.waitForFunction(() => {
      const t = document.getElementById("vps-badge")?.textContent || "";
      return t.includes("已连接") && t.includes("海外节点 (Google)") && t.includes("跨区互通");
    }, { timeout: 10000 });
    await ctrlPage.waitForFunction(() => {
      const t = document.getElementById("vps-badge")?.textContent || "";
      return t.includes("已连接") && t.includes("大陆节点 (VPS)");
    }, { timeout: 10000 });

    const hostID = (await hostPage.textContent("#my-id-btn")).replace(/\s+/g, "");
    const hostPass = (await hostPage.textContent("#my-temp-pass")).trim();
    console.log(`[e2e] Overseas host ID=${hostID} pass=${hostPass}`);

    // Open server & region routing tab on hostPage and run Axe accessibility audit!
    await hostPage.click("#tab-server");
    await hostPage.waitForSelector("#panel-server:not(.hidden)", { timeout: 4000 });
    const axeHost = await new AxeBuilder({ page: hostPage }).analyze();
    const seriousHost = axeHost.violations.filter((v) => v.impact === "critical" || v.impact === "serious");
    assert(seriousHost.length === 0, `host axe violations: ${JSON.stringify(seriousHost.map((v) => ({ id: v.id, nodes: v.nodes.length })))}`);

    // Test Address Book live online dot across Mainland -> Overseas!
    await ctrlPage.fill("#fav-id", hostID);
    await ctrlPage.fill("#fav-alias", "海外测试主机");
    await ctrlPage.click('#fav-form button[type="submit"]');
    await ctrlPage.waitForFunction(() => document.querySelector("#fav-tbody")?.textContent?.includes("在线"), { timeout: 8000 });
    console.log("[e2e] cross-region address book live online dot verified!");

    // Save cockpit screenshot
    await hostPage.screenshot({ path: path.join(ROOT, "tests/e2e/cockpit.png") });

    // Connect from Mainland Controller -> Overseas Host with FORCED RELAY!
    await ctrlPage.fill("#target-id", hostID);
    await ctrlPage.fill("#target-pass", hostPass);
    await ctrlPage.check("#chk-force-relay");
    await ctrlPage.click("#btn-connect");

    await ctrlPage.waitForSelector("#session-view:not(.hidden)", { timeout: 10000 });
    const badge = (await ctrlPage.textContent("#transport-badge")).trim();
    assert(badge === "大陆加密中继 (VPS) · E2EE", `expected Mainland VPS relay badge, got: ${badge}`);
    console.log(`[e2e] cross-region connected with badge: ${badge}`);

    // Verify real X11 1024x768 screen frame arrived on canvas
    await ctrlPage.waitForFunction(() => {
      const c = document.getElementById("remote-canvas");
      const s = document.getElementById("stream-stats")?.textContent || "";
      return c && c.width === 1024 && c.height === 768 && s.includes("1024×768");
    }, { timeout: 10000 });
    console.log("[e2e] real 1024x768 X11 E2EE canvas verified!");

    // Check host sees active session banner
    await hostPage.waitForSelector("#incoming-banner:not(.hidden)", { timeout: 6000 });

    // Open File Manager drawer: list, mkdir, upload, rename
    await ctrlPage.click('[data-drawer="files"]');
    await ctrlPage.waitForFunction(() => document.getElementById("fs-tbody")?.textContent?.includes("hello.txt"), { timeout: 6000 });

    const upFile = path.join(TMP, "upload-test.bin");
    const upBuf = crypto.randomBytes(40000);
    fs.writeFileSync(upFile, upBuf);
    await ctrlPage.setInputFiles("#fs-upload-input", upFile);
    await ctrlPage.waitForFunction(() => document.getElementById("fs-tbody")?.textContent?.includes("upload-test.bin"), { timeout: 8000 });
    const gotDisk = fs.readFileSync(path.join(HOST_ROOT, "upload-test.bin"));
    assert(Buffer.compare(upBuf, gotDisk) === 0, "uploaded file byte mismatch");
    console.log("[e2e] file manager upload byte-exact verified!");

    // Open Terminal drawer and run echo PULSEDESK_E2EE_OK
    await ctrlPage.click('[data-drawer="terminal"]');
    await ctrlPage.waitForFunction(() => document.getElementById("term-output")?.textContent?.includes("远程终端已就绪"), { timeout: 6000 });
    await ctrlPage.fill("#term-input", "echo PULSEDESK_E2EE_OK");
    await ctrlPage.click('#term-form button[type="submit"]');
    await ctrlPage.waitForFunction(() => document.getElementById("term-output")?.textContent?.includes("PULSEDESK_E2EE_OK"), { timeout: 6000 });
    console.log("[e2e] remote E2EE terminal verified!");

    // Open Tunnel drawer and forward local port -> backendPort, then perform real HTTP GET!
    await ctrlPage.click('[data-drawer="tunnel"]');
    await ctrlPage.fill("#tun-local-port", "0");
    await ctrlPage.fill("#tun-target-host", "127.0.0.1");
    await ctrlPage.fill("#tun-target-port", String(backendPort));
    await ctrlPage.click('#tunnel-form button[type="submit"]');
    await ctrlPage.waitForFunction(() => document.getElementById("tun-tbody")?.textContent?.includes("127.0.0.1:"), { timeout: 6000 });
    const tunText = await ctrlPage.textContent("#tun-tbody");
    const tunMatch = tunText.match(/127\.0\.0\.1:(\d+)\s*->/);
    assert(tunMatch, `cannot parse tunnel local port from: ${tunText}`);
    const tunLocalPort = Number(tunMatch[1]);
    const tunResp = await httpGet(`http://127.0.0.1:${tunLocalPort}/check`);
    assert(tunResp.status === 200 && tunResp.body === "E2EE_TUNNEL_REAL_BINARY_OK", `tunnel GET failed: ${JSON.stringify(tunResp)}`);
    console.log(`[e2e] real HTTP GET over E2EE TCP port tunnel (:${tunLocalPort} -> :${backendPort}) verified!`);

    // Axe audit on session view
    const axeSess = await new AxeBuilder({ page: ctrlPage }).analyze();
    const seriousSess = axeSess.violations.filter((v) => v.impact === "critical" || v.impact === "serious");
    assert(seriousSess.length === 0, `session axe violations: ${JSON.stringify(seriousSess.map((v) => ({ id: v.id, nodes: v.nodes.length })))}`);

    await ctrlPage.screenshot({ path: path.join(ROOT, "tests/e2e/session.png") });

    // Host clicks 一键断开远控 -> controller returns to cockpit!
    await hostPage.click("#btn-kick-all");
    await ctrlPage.waitForSelector("#cockpit-view:not(.hidden)", { timeout: 6000 });
    console.log("[e2e] host kickAll returned controller to cockpit!");

    // Check hbbs admin /status
    const stResp = await httpGet("http://127.0.0.1:21114/status");
    const stJSON = JSON.parse(stResp.body);
    assert(stJSON.onlinePeers >= 2 && stJSON.keyRequired === true, `unexpected hbbs status: ${stResp.body}`);

    assert(consoleErrors.length === 0, `console errors: ${consoleErrors.join("; ")}`);
    assert(pageErrors.length === 0, `page errors: ${pageErrors.join("; ")}`);
    console.log("\n=== PULSEDESK FULL E2E PASSED (0 errors, 0 critical/serious axe violations) ===");
  } finally {
    await cleanup();
  }
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
});
