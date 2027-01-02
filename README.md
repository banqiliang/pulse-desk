# PulseDesk — 双区智能分流（大陆 VPS + 海外 Google Cloud）端到端加密远程桌面系统

灵感源于 **RustDesk (`hbbs` / `hbbr`)** 架构，采用 **100% 纯 Go 1.24 标准库（零第三方 Go 依赖、`CGO_ENABLED=0`）** 独立设计实现，支持 **中国大陆自建 VPS（TCP/UDP）+ 海外 Google Cloud（HTTPS/WSS 443）双服务端智能分流与跨区互通**。

## 架构概览

| 组件 | 职责 | 协议 / 端口 |
| --- | --- | --- |
| `pulsedesk-hbbs` | 大陆 VPS ID 注册、NAT 类型探测、9 位设备号防劫持 (`UUID` + IP/公钥双校验)、Ed25519 设备证书签发、在线状态查询、LAN/P2P/中继选路 | `21115/tcp` (NAT), `21116/tcp+udp` (信令), `127.0.0.1:21114` (本地 `/status`) |
| `pulsedesk-hbbr` | 大陆 VPS **零知识盲中继**，仅凭 `sessionUUID` 配对并透传 AES-256-GCM 密文流，支持 `-k _` 公钥准入与令牌桶限速 | `21117/tcp` |
| `pulsedesk-cloud` | 海外 **Google Cloud 一体化 WebSocket 服务端**，单端口提供信令 (`/ws/hbbs`)、零知识盲中继 (`/ws/hbbr`)、NAT 探测 (`/ws/nat`)、大陆/海外 Geo-IP 判定 (`/geo`) 与健康检查 (`/status`) | `443/https+wss` (或 `$PORT`) |
| `pulsedesk-utils` | 运维工具：`genkey` / `validate-key` / `doctor <host-or-https-url>`（同时支持 VPS TCP/UDP 与 Google Cloud HTTPS/WSS 全链路自检） | CLI |
| `pulsedesk` | **双区智能分流一体化桌面客户端**（被控端 + 主控端），内置 APNIC 中国大陆 IP 段分类库、区域分流控制台、屏幕采集/键鼠/剪贴板、文件沙盒管理、远程终端与 E2EE TCP 端口隧道 | 动态监听 `21118/tcp` 直连 + 本地环回控制台 `127.0.0.1:0` |

## 双服务端智能分流与跨区互通机制

1. **智能地理分流 (`--region auto`，默认开启)**：
   - **中国大陆地区 (`CN`)**：并发探测识别到中国大陆公网 IP（或海外节点不可达）时，毫秒级早退并直连 **大陆 VPS 服务端**（原生 TCP/UDP 低延迟直连/中继，后台绝不向 Google 发起无效重连）。
   - **中国大陆以外地区（海外及港澳台）**：自动接入 **Google Cloud 海外服务端**（TLS 1.3 `wss://` 443 加密通道穿透企业防火墙）。
2. **跨大陆 ↔ 海外无缝互通**：
   - 海外节点主机在接入 Google 服务端的同时，自动在大陆 VPS 保持轻量待命订阅并携带双服多签证书 (`AltServerSigs`)；无论 **大陆控海外** 还是 **海外控大陆**，输入 9 位识别码即可自动路由并完成端到端加密握手 (`X25519 + Ed25519 + HKDF-SHA256 + AES-256-GCM + PBKDF2-SHA256`)。

## 一、服务端部署

### 1. 中国大陆 VPS 部署 (`pulsedesk-hbbs` + `pulsedesk-hbbr`)
放行防火墙端口：`21115/tcp`、`21116/tcp+udp`、`21117/tcp`（`127.0.0.1:21114/status` 默认仅监听环回地址）。

```bash
mkdir -p pulsedesk-server && tar -xzf pulsedesk-server-linux-amd64.tar.gz -C pulsedesk-server
cd pulsedesk-server
sudo ./install-vps.sh
pulsedesk-utils doctor 127.0.0.1
```

### 2. 海外 Google Cloud Run 部署 (`pulsedesk-cloud`)
仓库根目录已内置 `Procfile` 与 `cmd/cloudserver`，编译静态 Linux 二进制后即可一键部署到 Google Cloud Run：

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w -X main.version=1.1.0" -o server ./cmd/cloudserver
gcloud run deploy pulsedesk-global --source . --region us-west1 --allow-unauthenticated --timeout=3600
pulsedesk-utils doctor "https://<your-cloud-run-url>"
```

## 二、客户端双区配置与定制打包

1. 启动 `PulseDesk` 客户端，默认即启用 **「智能分流 (大陆走 VPS / 海外走 Google)」**；也可在「服务器与区域分流」标签页手动切换为「固定大陆节点」、「固定海外节点」或「自定义单服务器」。
2. **编译期内置大陆 VPS + 海外 Google 双服务端参数**（开箱双击即用）：
```bash
PULSEDESK_VERSION=1.1.0 \
PULSEDESK_CN_SERVER=vps.example.com:21116 \
PULSEDESK_CN_RELAY=vps.example.com:21117 \
PULSEDESK_CN_KEY=<大陆VPS的id_ed25519.pub内容> \
PULSEDESK_GLOBAL_SERVER=https://pulsedesk-global-xxxx.a.run.app \
node scripts/build-all.mjs
```

## 三、下载与自动发版 (GitHub Releases / Actions)

- **下载发行包**：前往 [GitHub Releases](https://github.com/banqiliang/pulse-desk/releases) 获取全部 7 个跨平台客户端/服务端压缩包与 `SHA256SUMS.txt` 校验文件。
- **自动发版**：推送 `v*` 标签或手动触发 [`.github/workflows/release.yml`](.github/workflows/release.yml)（支持传入 `baked_cn_server` / `baked_cn_relay` / `baked_cn_key` / `baked_global_server`）即可自动交叉编译并发布 Release。

## 四、开发与验证

```bash
go vet ./...
go test -count=1 -race -v ./...
node scripts/build-all.mjs
```
