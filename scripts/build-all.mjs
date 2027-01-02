import { execFileSync } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";

const ROOT = path.resolve(import.meta.dirname, "..");
const DIST = path.join(ROOT, "dist");
const STAGE = path.join(DIST, "_stage");

const VERSION = process.env.PULSEDESK_VERSION || "1.2.0";
const BAKED_SERVER = process.env.PULSEDESK_SERVER || "";
const BAKED_RELAY = process.env.PULSEDESK_RELAY || "";
const BAKED_KEY = process.env.PULSEDESK_KEY || "";
const BAKED_CN_SERVER = process.env.PULSEDESK_CN_SERVER || BAKED_SERVER;
const BAKED_CN_RELAY = process.env.PULSEDESK_CN_RELAY || BAKED_RELAY;
const BAKED_CN_KEY = process.env.PULSEDESK_CN_KEY || BAKED_KEY;
const BAKED_GLOBAL_SERVER = process.env.PULSEDESK_GLOBAL_SERVER || "";
const BAKED_GLOBAL_RELAY = process.env.PULSEDESK_GLOBAL_RELAY || "";
const BAKED_GLOBAL_KEY = process.env.PULSEDESK_GLOBAL_KEY || "";

const serverLD = `-s -w -X main.version=${VERSION}`;
const cloudLD = [
  "-s -w",
  `-X main.version=${VERSION}`,
  BAKED_CN_SERVER ? `-X main.defaultCNBridgeHBBS=${BAKED_CN_SERVER}` : "",
  BAKED_CN_RELAY ? `-X main.defaultCNBridgeHBBR=${BAKED_CN_RELAY}` : "",
  BAKED_CN_KEY ? `-X main.defaultCNBridgeKey=${BAKED_CN_KEY}` : "",
]
  .filter(Boolean)
  .join(" ");
const clientLD = [
  "-s -w",
  `-X main.version=${VERSION}`,
  BAKED_SERVER ? `-X main.defaultServer=${BAKED_SERVER}` : "",
  BAKED_RELAY ? `-X main.defaultRelay=${BAKED_RELAY}` : "",
  BAKED_KEY ? `-X main.defaultKey=${BAKED_KEY}` : "",
  BAKED_CN_SERVER ? `-X main.defaultCNServer=${BAKED_CN_SERVER}` : "",
  BAKED_CN_RELAY ? `-X main.defaultCNRelay=${BAKED_CN_RELAY}` : "",
  BAKED_CN_KEY ? `-X main.defaultCNKey=${BAKED_CN_KEY}` : "",
  BAKED_GLOBAL_SERVER ? `-X main.defaultGlobalServer=${BAKED_GLOBAL_SERVER}` : "",
  BAKED_GLOBAL_RELAY ? `-X main.defaultGlobalRelay=${BAKED_GLOBAL_RELAY}` : "",
  BAKED_GLOBAL_KEY ? `-X main.defaultGlobalKey=${BAKED_GLOBAL_KEY}` : "",
]
  .filter(Boolean)
  .join(" ");

function run(cmd, args, opts = {}) {
  execFileSync(cmd, args, { stdio: "inherit", cwd: ROOT, ...opts });
}

function goBuild(goos, goarch, pkg, outFile, ldflags) {
  fs.mkdirSync(path.dirname(outFile), { recursive: true });
  const env = {
    ...process.env,
    CGO_ENABLED: "0",
    GOOS: goos,
    GOARCH: goarch,
  };
  console.log(`[build] ${goos}/${goarch} ${pkg} -> ${path.relative(ROOT, outFile)}`);
  run("go", ["build", "-trimpath", `-ldflags=${ldflags}`, "-o", outFile, pkg], { env });
}

function sha256File(filePath) {
  const hash = crypto.createHash("sha256");
  hash.update(fs.readFileSync(filePath));
  return hash.digest("hex");
}

function main() {
  fs.rmSync(DIST, { recursive: true, force: true });
  fs.mkdirSync(STAGE, { recursive: true });

  const artifacts = [];

  // 1-2. VPS & Cloud server tarballs (linux/amd64, linux/arm64)
  for (const arch of ["amd64", "arm64"]) {
    const dir = path.join(STAGE, `server-${arch}`);
    fs.mkdirSync(dir, { recursive: true });
    goBuild("linux", arch, "./cmd/hbbs", path.join(dir, "pulsedesk-hbbs"), serverLD);
    goBuild("linux", arch, "./cmd/hbbr", path.join(dir, "pulsedesk-hbbr"), serverLD);
    goBuild("linux", arch, "./cmd/cloudserver", path.join(dir, "pulsedesk-cloud"), cloudLD);
    goBuild("linux", arch, "./cmd/pulsedesk-utils", path.join(dir, "pulsedesk-utils"), serverLD);
    for (const f of ["install-vps.sh", "pulsedesk-hbbs.service", "pulsedesk-hbbr.service", "docker-compose.yml", "Dockerfile.server"]) {
      fs.copyFileSync(path.join(ROOT, "deploy", f), path.join(dir, f));
    }
    fs.chmodSync(path.join(dir, "install-vps.sh"), 0o755);
    const out = path.join(DIST, `pulsedesk-server-linux-${arch}.tar.gz`);
    run("tar", ["-czf", out, "-C", dir, "."]);
    artifacts.push(out);
  }

  // 3. Windows x64 client (.exe with embedded PE .rsrc icon from cmd/pulsedesk/rsrc_windows_amd64.syso)
  const winOut = path.join(DIST, "PulseDesk-Windows-x64.exe");
  goBuild("windows", "amd64", "./cmd/pulsedesk", winOut, `${clientLD} -H=windowsgui`);
  artifacts.push(winOut);

  // 4-5. macOS arm64 & x64 (.app bundle zip with AppIcon.icns)
  for (const [label, arch] of [
    ["arm64", "arm64"],
    ["x64", "amd64"],
  ]) {
    const bundleRoot = path.join(STAGE, `mac-${label}`);
    const appDir = path.join(bundleRoot, "PulseDesk.app");
    const macOSDir = path.join(appDir, "Contents", "MacOS");
    const resDir = path.join(appDir, "Contents", "Resources");
    fs.mkdirSync(macOSDir, { recursive: true });
    fs.mkdirSync(resDir, { recursive: true });

    const binPath = path.join(macOSDir, "PulseDesk");
    goBuild("darwin", arch, "./cmd/pulsedesk", binPath, clientLD);
    fs.chmodSync(binPath, 0o755);

    fs.copyFileSync(path.join(ROOT, "assets", "AppIcon.icns"), path.join(resDir, "AppIcon.icns"));
    const plist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleName</key><string>PulseDesk</string>
  <key>CFBundleDisplayName</key><string>PulseDesk</string>
  <key>CFBundleIdentifier</key><string>io.pulsedesk.client</string>
  <key>CFBundleVersion</key><string>${VERSION}</string>
  <key>CFBundleShortVersionString</key><string>${VERSION}</string>
  <key>CFBundleExecutable</key><string>PulseDesk</string>
  <key>CFBundleIconFile</key><string>AppIcon</string>
  <key>CFBundlePackageType</key><string>APPL</string>
  <key>NSHighResolutionCapable</key><true/>
</dict>
</plist>
`;
    fs.writeFileSync(path.join(appDir, "Contents", "Info.plist"), plist, "utf8");
    const out = path.join(DIST, `PulseDesk-macOS-${label}.zip`);
    run("zip", ["-qry", out, "PulseDesk.app"], { cwd: bundleRoot });
    artifacts.push(out);
  }

  // 6-7. Linux x64 & arm64 tarballs (.desktop + icon)
  for (const [label, arch] of [
    ["x64", "amd64"],
    ["arm64", "arm64"],
  ]) {
    const dir = path.join(STAGE, `linux-${label}`);
    fs.mkdirSync(dir, { recursive: true });
    const binPath = path.join(dir, "pulsedesk");
    goBuild("linux", arch, "./cmd/pulsedesk", binPath, clientLD);
    fs.chmodSync(binPath, 0o755);
    fs.copyFileSync(path.join(ROOT, "assets", "pulsedesk-icon.png"), path.join(dir, "pulsedesk-icon.png"));
    const desktop = `[Desktop Entry]
Type=Application
Name=PulseDesk 远控
Comment=自建 VPS 端到端加密远程桌面与端口隧道客户端
Exec=./pulsedesk
Icon=pulsedesk-icon.png
StartupWMClass=pulsedesk
Terminal=false
Categories=Network;RemoteAccess;
`;
    fs.writeFileSync(path.join(dir, "pulsedesk.desktop"), desktop, "utf8");
    const out = path.join(DIST, `PulseDesk-Linux-${label}.tar.gz`);
    run("tar", ["-czf", out, "-C", dir, "."]);
    artifacts.push(out);
  }

  fs.rmSync(STAGE, { recursive: true, force: true });

  const sums = artifacts.map((f) => `${sha256File(f)}  ${path.basename(f)}`).join("\n") + "\n";
  fs.writeFileSync(path.join(DIST, "SHA256SUMS.txt"), sums, "utf8");

  console.log("\n=== PulseDesk Release Artifacts ===");
  for (const f of artifacts) {
    const st = fs.statSync(f);
    console.log(`  ${path.basename(f).padEnd(36)} ${(st.size / (1024 * 1024)).toFixed(2)} MB`);
  }
  console.log("  SHA256SUMS.txt");
}

main();
