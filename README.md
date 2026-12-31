# PulseDesk — 自建 VPS 端到端加密远程桌面系统

灵感源于 **RustDesk (`hbbs` / `hbbr`)** 架构，采用 **100% 纯 Go 1.24 标准库（零第三方 Go 依赖、`CGO_ENABLED=0`）** 独立设计实现，无 AGPL 协议耦合。

## 架构概览

| 组件 | 职责 | 端口 |
| --- | --- | --- |
| `pulsedesk-hbbs` | ID 注册、NAT 类型探测、9 位设备号防劫持 (`UUID` + IP/公钥双校验)、Ed25519 设备证书签发、在线状态查询、LAN/P2P/中继选路 | `21115/tcp` (NAT), `21116/tcp+udp` (信令), `127.0.0.1:21114` (本地 `/status`) |
| `pulsedesk-hbbr` | **零知识盲中继**，仅凭 `sessionUUID` 配对并透传 AES-256-GCM 密文流，支持 `-k _` 公钥准入与单会话/全局令牌桶限速 | `21117/tcp` |
| `pulsedesk-utils` | 运维工具：`genkey` / `validate-key` / `doctor <host>` 端口与 NAT 自检 | CLI |
| `pulsedesk` | **一体化桌面客户端**（同时支持被控端与主控端），内置本地控制台 UI、屏幕采集/键鼠/剪贴板、文件沙盒管理、脱敏远程终端与 TCP 端口隧道 | 动态监听 `21118/tcp` 直连 + 环回控制台 `127.0.0.1:0` |

## 与 RustDesk 架构对比

- **相同理念**：`hbbs` + `hbbr` 双服务拆分、`id_ed25519`/`id_ed25519.pub` 与 `-k _` 强制公钥准入、30s 在线窗口与防劫持注册、盲中继配对、`network_mode: host` 推荐部署。
- **差异与增强**：纯 Go 零依赖极简构建（服务端+客户端单二进制分发），原生内建 **端到端加密 TCP 端口转发隧道**，采用 `X25519 + HKDF-SHA256 + AES-256-GCM` 传输与 `PBKDF2-SHA256` 挑战应答口令认证（绝不落盘远端密码）。

## 一、VPS 服务端部署

### 放行防火墙端口
- `21115/tcp`（TCP NAT 探测）
- `21116/tcp` 与 `21116/udp`（ID 注册、心跳、连接信令）
- `21117/tcp`（加密盲中继）

> **注意**：`127.0.0.1:21114/status` 默认仅监听环回地址，请勿对外网开放。

### 方式 A：systemd 一键安装
```bash
mkdir -p pulsedesk-server && tar -xzf pulsedesk-server-linux-amd64.tar.gz -C pulsedesk-server
cd pulsedesk-server
sudo ./install-vps.sh
pulsedesk-utils doctor 127.0.0.1
```

### 方式 B：Docker Compose（需 `network_mode: host`）
```bash
cd deploy
docker compose up -d --build
cat ./data/id_ed25519.pub
```

## 二、客户端配置与定制打包

1. 启动 `PulseDesk` 客户端，在「VPS 服务器配置」标签页填入：
   - **ID 服务器**：`your-vps-ip-or-domain:21116`
   - **中继服务器**：留空自动与 ID 服务器同域 `21117`
   - **服务器公钥**：填入 VPS 生成的 `id_ed25519.pub` 内容
2. **可选：编译期内置专属 VPS 地址与公钥**（双击即用，免手动填配置）：
```bash
PULSEDESK_SERVER=vps.example.com:21116 \
PULSEDESK_KEY=<id_ed25519.pub内容> \
node scripts/build-all.mjs
```

## 三、下载与自动发版 (GitHub Releases / Actions)

- **下载发行包**：前往 [GitHub Releases](https://github.com/banqiliang/pulse-desk/releases) 获取全部 7 个平台二进制包与 `SHA256SUMS.txt` 校验文件。
- **自动发版**：推送 `v*` 标签即可触发 [`.github/workflows/release.yml`](.github/workflows/release.yml) 自动运行测试、交叉编译全部 7 个产物并创建/更新 Release：
  ```bash
  git tag v1.0.1 && git push origin v1.0.1
  ```
- **手动定制打包**：在 GitHub Actions 页面手动触发 `Release` 工作流（`workflow_dispatch`），可填入 `baked_server` / `baked_relay` / `baked_key` 生成预置专属 VPS 参数的客户端并从 Actions Artifacts 下载。

## 四、开发与验证

```bash
go vet ./...
go test -race -v ./...
node scripts/build-all.mjs
```

