# PulseDesk — 全平台（电脑 + 安卓 + iOS + 免签 PWA）双区智能分流端到端加密远程控制

灵感源于 **RustDesk (`hbbs` / `hbbr`)** 架构，服务端与桌面端采用 **100% 纯 Go 1.24 标准库（零第三方 Go 依赖、`CGO_ENABLED=0`）** 实现，移动端采用 **Flutter + 原生 Kotlin/Swift 双向桥接 + 浏览器原生 WebCrypto 免签 PWA** 实现，支持 **中国大陆自建 VPS（TCP/UDP）+ 海外 Google Cloud（HTTPS/WSS 443）双服务端智能分流与跨区双向互通**。

## 全平台矩阵（v1.2.1 · 9 大发行包 + 免签 PWA）

| 平台 | 发行包 / 入口 | 控制其他设备（主控） | 被其他设备远程控制（被控） |
| --- | --- | --- | --- |
| **Windows x64** | `PulseDesk-Windows-x64.exe` | 完整桌面远控、安卓导航键、文件管理、终端、TCP 隧道 | 原生 GDI `CreateDIBSection` 采集、键鼠/剪贴板注入、文件沙盒、PowerShell 终端 |
| **macOS (Apple Silicon / Intel)** | `PulseDesk-macOS-{arm64,x64}.zip` | 同上 | 屏幕采集、键鼠注入、文件沙盒、Bash/Zsh 终端 |
| **Linux (x64 / arm64)** | `PulseDesk-Linux-{x64,arm64}.tar.gz` | 同上 | X11 采集、`xdotool`/`wtype` 注入、文件沙盒、Shell 终端 |
| **Android 原生客户端** | `PulseDesk-Android.apk` | 双区智能分流、触屏直点 / 虚拟触控板光标、双指缩放、电脑与安卓快捷键、E2EE 文件收发、远程终端 | **完整双向控制**：前台 `MediaProjection` 实时屏幕共享 + `AccessibilityService` 全局点击/滑动/长按右键/滚轮滑动/返回/主页/最近任务/文字输入 + 安全沙盒文件管理 |
| **iOS 原生客户端** | `PulseDesk-iOS-unsigned.ipa` | 同 Android 主控全部能力 | `ReplayKit` (`RPScreenRecorder`) 实时屏幕直播共享 + `Documents` 安全文件收发箱（可通过 AltStore / Sideloadly / TrollStore 侧载或自签） |
| **iOS / Android 免签全屏 PWA** | 直接用 Safari / Chrome 打开海外 Cloud 节点并「添加到主屏幕」 | 100% 浏览器原生 **WebCrypto E2EE**，内置大陆 VPS 零知识加密网桥，免 Apple 开发者账号、永不过期 | 支持桌面浏览器 `getDisplayMedia` 屏幕共享与虚拟文件收发箱 |
| **服务端 (Linux amd64 / arm64)** | `pulsedesk-server-linux-{amd64,arm64}.tar.gz` | 内含大陆 VPS 组件 `pulsedesk-hbbs` / `pulsedesk-hbbr`、海外云组件 `pulsedesk-cloud` 与自检工具 `pulsedesk-utils` | 零知识盲中继（服务端无法解密任何一帧画面或文件） |

## 双服务端智能分流与跨区互通机制

1. **智能地理分流 (`--region auto`，全平台默认开启)**：
   - **中国大陆地区 (`CN`)**：识别到中国大陆公网 IP（或海外节点不可达）时，毫秒级自动接入 **大陆 VPS 服务端**（原生 TCP/UDP 低延迟直连/中继）。
   - **中国大陆以外地区（海外及港澳台）**：自动接入 **Google Cloud 海外服务端**（TLS 1.3 `wss://` 443 通道穿透防火墙）。
2. **跨大陆 ↔ 海外 & 手机 ↔ 电脑无缝双向互通**：
   - 海外节点设备自动在大陆 VPS 保持轻量待命订阅并携带双服多签证书 (`AltServerSigs`)；无论 **手机控电脑**、**电脑控安卓手机**、**手机控手机**，还是 **大陆 ↔ 海外跨区远控**，输入 9 位识别码即可完成端到端加密握手 (`X25519 + Ed25519 + HKDF-SHA256 + AES-256-GCM + PBKDF2-SHA256`)。

## 一、移动端使用指南（Android / iOS）

### 1. Android 双向控制（手机控电脑 + 电脑/手机控安卓手机）
1. 下载并安装 Release 中的 **`PulseDesk-Android.apk`**。
2. **控制电脑或其他手机**：在底部「远程控制」页输入对方 9 位识别码与访问密码即可连接；底部工具栏支持一键切换 **「触屏直点 / 虚拟触控板光标」**、双指缩放、软键盘、电脑与安卓系统快捷键、E2EE 文件上传下载与远程终端。
3. **让电脑或其他手机控制本台安卓手机**（切换到「本机被控」页，仅需两步授权）：
   - 点击 **「1. 开启共享」** 授予 `MediaProjection` 屏幕画面实时采集权限；
   - 点击 **「2. 去开启」** 在系统「无障碍 → PulseDesk 远程触控服务」中打开开关，即可在电脑端或另一台手机上直接点击、滑动、长按、滚轮上下翻页及触发安卓「返回 / 主页 / 最近任务 / 通知栏」。

### 2. iPhone / iPad 两种安装方式（推荐免签全屏 PWA + 可选原生 IPA）
- **方式 A — 免签全屏 PWA（零证书、免越狱、永不过期，推荐）**：
  1. 使用 iPhone / iPad 自带 **Safari** 打开您的 `pulsedesk-cloud` HTTPS 地址；
  2. 点击底部 **「分享」图标 → 「添加到主屏幕」**，即可以全屏独立 App 形态运行，直接控制大陆 VPS 与海外 Google 节点上的所有电脑与手机！
- **方式 B — 原生 iOS 客户端 (`PulseDesk-iOS-unsigned.ipa`)**：
  1. 从 GitHub Releases 下载 `PulseDesk-iOS-unsigned.ipa`；
  2. 使用 **AltStore / Sideloadly / Feather / TrollStore** 签名安装，支持双区主控及 `ReplayKit` 屏幕直播共享与文件收发。

## 二、服务端部署

### 1. 中国大陆 VPS 部署 (`pulsedesk-hbbs` + `pulsedesk-hbbr`)
放行防火墙端口：`21115/tcp`、`21116/tcp+udp`、`21117/tcp`。

```bash
mkdir -p pulsedesk-server && tar -xzf pulsedesk-server-linux-amd64.tar.gz -C pulsedesk-server
cd pulsedesk-server
sudo ./install-vps.sh
pulsedesk-utils doctor 127.0.0.1
```

### 2. 海外 Google Cloud Run 部署 (`pulsedesk-cloud` + 免签 WebCrypto PWA)
```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath \
  -ldflags="-s -w -X main.version=1.2.1 -X main.defaultCNBridgeHBBS=<大陆VPS_IP>:21116 -X main.defaultCNBridgeHBBR=<大陆VPS_IP>:21117 -X main.defaultCNBridgeKey=<大陆VPS公钥>" \
  -o server ./cmd/cloudserver
gcloud run deploy pulsedesk-global --source . --region us-west1 --allow-unauthenticated --timeout=3600
pulsedesk-utils doctor "https://<your-cloud-run-url>"
```

## 三、开发与自动化测试

```bash
# Go 服务端与桌面端测试 + Playwright E2E（含移动端 iPhone 免签 PWA 双向 E2EE 测试）
go vet ./...
go test -count=1 -race -v ./...
node tests/e2e/pulsedesk.e2e.mjs
node tests/e2e/pwa-mobile.e2e.mjs

# Flutter 移动端静态分析 + Dart↔Go 双向端到端加密集成测试 + Android APK 构建
cd mobile
flutter analyze
flutter test --reporter expanded
flutter build apk --release
```
