# ServerInfo · 服务器实时状态探针

轻量、零依赖的服务器监控探针：**单文件 Go 服务端 + 单文件 Agent**，通过网页实时展示每台子服务器的
CPU、内存、Swap、磁盘与网络，**访客可直接查看**，Agent 上报使用 **HMAC 签名做身份校验**（不依赖 IP 白名单，
动态 IP / NAT 环境同样可用）。

![dashboard](docs/dashboard-desktop.png)

## 功能

**服务端**
- 内嵌网页（无 CDN、无构建步骤），深色玻璃拟态 + 响应式布局，手机端自适应
- **WebSocket 实时推送**（`/api/ws`）：Agent 上报即推送，断线自动重连，失败时自动降级轮询
- 简洁扁平的深色界面，卡片内迷你曲线；点击节点进入详情页
- 详情页含 **逻辑处理器视图**（每核占用柱状图，类似 Windows 任务管理器）、CPU/内存/网络/Swap 趋势图与分区明细
- 集群总览：在线节点数、平均 CPU、内存/磁盘汇总
- 离线判定（默认 90 秒无上报），离线卡片自动变暗
- 管理后台：签发/吊销 Agent 密钥、解绑节点、删除节点、一键复制安装命令
- `/download/` 分发二进制与安装脚本，方便批量部署
- 节点与历史持久化到 `data/nodes.json`，重启不丢；历史占用硬上限 **128 MB**，超出自动淘汰最旧样本

**Agent**
- Linux / Windows 原生采集，纯标准库（无 gopsutil 等第三方依赖）
- CPU（含型号与核数）、内存、Swap/页面文件、分区、网络速率、负载、运行时长
- 自动重试 + 指数退避，上报间隔可由服务端下发
- 单文件运行，systemd 服务 / Windows 计划任务随安装脚本自动注册

**安全**
- 每个 Agent 一把 `id.secret` 密钥，请求使用 HMAC-SHA256 签名
- 校验时间戳窗口（±5 分钟）+ nonce 防重放
- 密钥与节点 ID 首次上报即绑定；节点归属校验，杜绝冒用他人节点 ID
- 管理 API 使用独立管理员令牌，常量时间比较；未配置时自动关闭
- 支持 HTTPS（`-tls-cert/-tls-key`），兼容反向代理

**交付**
- 一键安装脚本 2 合 1：`both`（同时安装）/ `agent`（仅客户端）/ `server`（仅服务端）
- 预编译：`linux/amd64`、`linux/arm64`、`windows/amd64`、`windows/arm64`

## 架构

```
 子服务器 A ─┐
 子服务器 B ─┼─ POST /api/report (HMAC 签名) ─▶  ServerInfo 服务端
 子服务器 C ─┘                                    │  data/nodes.json  tokens.json
                                                  │
 浏览器（访客，只读） ◀── WebSocket /api/ws ─────────┘
```

服务端只做两件事：校验 Agent 身份并存储快照；把快照通过 WebSocket 推给网页
（新上报立即广播，另有 5 秒心跳刷新在线状态）。

## 截图

| 节点详情 | 管理后台 |
| --- | --- |
| ![detail](docs/dashboard-detail.png) | ![admin](docs/admin-panel.png) |

| 移动端总览 | 移动端详情 |
| --- | --- |
| ![mobile](docs/dashboard-mobile.png) | ![mobile detail](docs/dashboard-mobile-detail.png) |

## 一键安装（推荐）

安装脚本会根据发行包自身位置或服务端 `/download/` 下载对应架构的二进制，自动写配置、注册服务。
**服务端地址与密钥都在安装时设置**。

### Linux

```bash
# 交互式（推荐）：选择 1 同时安装 / 2 仅客户端 / 3 仅服务端
curl -fsSL http://<服务器IP>:8080/download/install.sh -o install.sh
sudo bash install.sh

# 非交互：同时安装，Agent 上报到本机
sudo bash install.sh --mode both --server http://<服务器IP>:8080

# 仅客户端（把本机接到已有服务端）
sudo bash install.sh --mode agent \
  --server http://<服务器IP>:8080 --token 'web1.6f1c…'

# 仅服务端
sudo bash install.sh --mode server --port 8080
```

常用参数：

| 参数 | 说明 |
| --- | --- |
| `--mode both\|agent\|server` | 安装类型，缺省进入交互菜单 |
| `--server URL` | 客户端上报地址（含 `http(s)://`） |
| `--token id.secret` | 客户端密钥；服务端模式下可省略（自动为 Agent 生成） |
| `--port 8080` | 服务端监听端口 |
| `--admin-token TOKEN` | 管理令牌，缺省随机生成并打印 |
| `--public-url URL` | 对外地址，用于生成安装命令 |
| `--source DIR\|URL` | 二进制来源目录，或从服务端 `/download` 拉取 |
| `--dir PATH` / `--data DIR` / `--config DIR` | 自定义安装/数据/配置目录 |
| `--no-service` | 只安装文件与配置，不注册 systemd（容器/免 root 用） |
| `--no-autostart` | 免 root 安装时不写入 crontab 自启 |
| `--update` | **更新**已安装的二进制（保留配置、数据、密钥绑定） |
| `--uninstall [--purge]` | 卸载（`--purge` 同时删除数据） |

交互菜单里同样提供 `4) 更新` 与 `5) 卸载`。

更新（只替换二进制并重启服务，配置/数据/密钥绑定全部保留）：

```bash
sudo bash install.sh --update --source ./dist   # 从本地发行包更新
sudo bash install.sh --update                   # 或自动从当前服务端 /download 拉取
```

免 root（无 sudo）安装 Agent：加 `--no-service`，脚本会装到 `~/serverinfo`、写入用户 crontab 开机自启：

```bash
bash install.sh --mode agent --no-service --server https://info.example.com --token 'web1.xxxx'
```

安装完成后：

```bash
systemctl status serverinfo-server      # 服务端
systemctl status serverinfo-agent       # 客户端
journalctl -u serverinfo-agent -f       # 实时日志
```

### Windows（管理员 PowerShell）

```powershell
# 交互式菜单
iwr http://<服务器IP>:8080/download/install.ps1 -OutFile install.ps1
powershell -ExecutionPolicy Bypass -File .\install.ps1

# 非交互
.\install.ps1 -Mode both   -ServerUrl http://<服务器IP>:8080
.\install.ps1 -Mode agent  -ServerUrl http://<服务器IP>:8080 -Token 'web1.6f1c…'
.\install.ps1 -Mode server -Port 8080
```

- 安装目录：`C:\Program Files\ServerInfo`，数据目录：`C:\ProgramData\ServerInfo`
- 通过 **计划任务**（SYSTEM，开机自启，失败自动重启）托管，并自动放行入站端口
- 管理：`Get-ScheduledTask -TaskName "ServerInfo *"`、`Stop-ScheduledTask -TaskName "ServerInfo Server"`
- 更新：`.\install.ps1 -Update`（保留配置与数据）
- 卸载：`.\install.ps1 -Uninstall [-Purge]`
- 无管理员权限时可用 `-NoService` 做免服务安装（只落文件与配置，需自定义可写目录）

## 手动运行

```bash
# 服务端
./serverinfo-server run -listen :8080 -data ./data -dist ./dist -admin-token 'change-me'

# 签发 Agent 密钥（-plain 只输出 id.secret，便于脚本使用）
./serverinfo-server token create -name web-1 -plain
# → web-1.9f2c…

# 客户端（前台）
./serverinfo-agent -server http://127.0.0.1:8080 -token 'web-1.9f2c…' -interval 5s
```

服务端运行中也可以直接用 `token create` 新增密钥，无需重启（会自动重新加载 `tokens.json`）。

## 配置

### 服务端

| 参数 | 环境变量 | 默认值 | 说明 |
| --- | --- | --- | --- |
| `-listen` | `SERVERINFO_LISTEN` | `:8080` | 监听地址 |
| `-data` | `SERVERINFO_DATA` | `./data` | 数据目录（`nodes.json`、`tokens.json`） |
| `-dist` | `SERVERINFO_DIST` | `./dist` | `/download/` 根目录 |
| `-admin-token` | `SERVERINFO_ADMIN_TOKEN` | 空 | 管理令牌，空则管理 API 关闭（网页只读） |
| `-offline-after` | `SERVERINFO_OFFLINE_AFTER` | `90s` | 超过该时长无上报即离线 |
| `-history` | `SERVERINFO_HISTORY` | `240` | 每节点保留的历史采样数 |
| `-history-max-mb` | `SERVERINFO_HISTORY_MAX_MB` | `128` | 历史存储预算（MB，硬上限 128） |
| `-interval` | `SERVERINFO_INTERVAL` | `5` | 下发给 Agent 的上报间隔（秒，3–600） |
| `-public-url` | `SERVERINFO_PUBLIC_URL` | 空 | 生成安装命令/回调用的对外地址 |
| `-tls-cert` / `-tls-key` | `SERVERINFO_TLS_CERT/KEY` | 空 | 启用 HTTPS |
| `-v` | — | 关 | 详细请求日志 |

### Agent

| 参数 | 环境变量 | 默认值 | 说明 |
| --- | --- | --- | --- |
| `-server` | `SERVERINFO_SERVER` | 必填 | 服务端地址 |
| `-token` | `SERVERINFO_TOKEN` | 必填 | `id.secret` |
| `-id` | `SERVERINFO_ID` | 主机名 | 节点 ID（仅允许字母数字 `. - _ : @`） |
| `-interval` | `SERVERINFO_INTERVAL` | `5s` | 上报间隔（服务端下发优先，范围 3–600 秒） |
| `-insecure` | — | 关 | 跳过 TLS 校验（自签证书场景） |
| `-once` / `-dump` | — | — | 单次上报 / 仅打印采集结果（调试） |
| `-quiet` / `-v` | — | — | 静默 / 详细日志 |

## 安全模型

> 身份校验完全基于密钥签名，**没有任何 IP 白名单或固定 IP 假设**，适配家庭宽带、NAT、CGNAT、云主机弹性 IP。

1. **密钥**：`token = "<keyID>.<32 字节 hex secret>"`，仅签发时展示一次；服务端 `tokens.json`（0600）保存
   secret 用于校验，Agent 侧配置 `agent.env`（0640 root:serverinfo）。
2. **签名**：每次上报（`POST /api/report`）携带
   `X-Agent-Key`、`X-Agent-Timestamp`、`X-Agent-Nonce`、`X-Agent-Signature`：

   ```
   canonical = "v1\n" + keyID + "\n" + timestamp + "\n" + nonce + "\n" + path + "\n" + sha256hex(body)
   signature = hex(HMAC-SHA256(secret, canonical))
   ```

3. **服务端按顺序校验**：密钥存在 → 时间戳在 ±5 分钟内 → HMAC 常量时间比较 → nonce 未被使用（10 分钟缓存）
   → 密钥与节点绑定一致 → 节点 ID 未被其他密钥占用 → 写入快照。任一步失败均返回 401/403/409，并记录来源。
4. **绑定**：密钥首次成功上报时与该 `node_id` 绑定；同一密钥换节点会被拒绝（403），需在后台“解绑”或用新密钥。
5. **归属**：不同密钥使用同一 `node_id` 会被拒绝（409），防止顶替他人节点。
6. **管理 API**：`Authorization: Bearer <admin-token>`，常量时间比较；未设置 `-admin-token` 时返回 503。
7. **传输**：生产环境建议启用 `-tls-cert/-tls-key` 或放在 Nginx/Caddy 后面；TLS 由标准库实现，最低 TLS 1.2。
8. **其它限制**：上报 body ≤ 512 KiB；nonce 缓存上限 2 万条；离线节点不参与汇总。

密钥轮换：后台“吊销”旧密钥 → 生成新密钥 → 更新 Agent 配置 → 重启 Agent。删除节点后，原密钥可重新绑定。

## 历史与存储上限

- 每个节点默认保留 `-history 240` 个采样点（3 秒上报约 12 分钟，5 秒约 20 分钟）
- 全局历史预算 **128 MB**（`-history-max-mb`，超过 128 会被自动钳制）：
  - 内存中按样本数计费，写入磁盘时再按实际 JSON 大小裁剪
  - 超出预算时**自动淘汰最旧的样本**，不会影响最新数据与节点列表
  - `nodes.json` 采用「临时文件 + rename」原子写入，预算已按双份计入，目录峰值不超过 128 MB
- 服务端每 10 秒落盘一次，异常退出最多丢失 10 秒历史
- `/api/meta` 会返回 `history_samples` 与 `history_limit_mb`，方便排查

## HTTP API

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/` | 网页看板（公开） |
| GET | `/api/nodes` | 全部节点快照 + 汇总（公开，含历史） |
| GET | `/api/nodes/{id}` | 单节点详情（公开，完整历史） |
| GET | `/api/ws` | WebSocket 实时快照（文本帧 JSON，上报即推 + 5s 心跳） |
| GET | `/api/meta` | 版本、间隔、在线阈值、是否启用管理 |
| GET | `/healthz` | 健康检查 |
| GET | `/download/{file}` | 二进制/安装脚本下载 |
| POST | `/api/report` | Agent 上报（HMAC 必需） |
| GET/POST | `/api/admin/tokens` | 列出/创建密钥（Bearer 管理员令牌） |
| DELETE | `/api/admin/tokens/{id}` | 吊销密钥 |
| POST | `/api/admin/tokens/{id}/reset` | 解绑密钥的节点绑定 |
| DELETE | `/api/admin/nodes/{id}` | 删除节点 |
| GET | `/api/admin/check` | 校验管理员令牌 |

反向代理（Nginx）示例：

```nginx
# WebSocket 需要转发 Upgrade（放在 http 块 / conf.d 顶层）
map $http_upgrade $si_connection_upgrade {
    default upgrade;
    ""      close;
}

server {
    listen 443 ssl;
    server_name info.example.com;
    # ssl_certificate / ssl_certificate_key ...

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection $si_connection_upgrade;
        proxy_buffering off;
        proxy_read_timeout 3600s;
    }
}
```

## 从源码构建

要求：Go ≥ 1.24（本项目在 Go 1.27.4 上构建与测试），无需 CGO。

```bash
export PATH="/path/to/go/bin:$PATH"
bash scripts/build.sh 1.4.2        # 交叉编译全部目标到 dist/
make test                          # go test ./...
make build                         # 本机平台 → bin/
```

产物：

```
dist/serverinfo-server-{linux,windows}-{amd64,arm64}[.exe]
dist/serverinfo-agent-{linux,windows}-{amd64,arm64}[.exe]
dist/install.sh  dist/install.ps1  dist/SHA256SUMS
```

## 测试

自动化测试：

```bash
go vet ./...
go test ./... -v
```

覆盖：正常上报与看板数据、未知密钥/错误签名/过期时间戳/篡改 body/重放、密钥与节点绑定、
节点归属冲突、WebSocket 握手与快照帧、管理 API 鉴权与吊销、网页与静态资源、持久化、
**历史 128MB 预算与超限裁剪**、离线判定、运行中新增密钥热加载。

手工/集成测试（均已执行）：

| 场景 | 结果 |
| --- | --- |
| Windows 11 amd64：服务端 + Agent（5s 间隔）实时上报、WebSocket、每核 CPU、详情页、管理后台签发密钥 | 通过 |
| Windows：`-offline-after 5s` 停止上报 7 秒后节点判定离线、汇总归零 | 通过 |
| Windows：`install.ps1 -Mode both -NoService` 安装 → 启动 → 上报 → 卸载 | 通过 |
| Ubuntu 26.04 (WSL2) amd64：Linux 采集（CPU/内存/Swap/磁盘/负载/每核）、上报、静态资源、下载、WebSocket | 通过 |
| Ubuntu：`install.sh --mode both`（systemd）安装、双服务自启、自动生成管理员令牌与 Agent 密钥、绑定校验、重启恢复、`--uninstall --purge` | 通过 |
| Ubuntu：`install.sh --mode agent` / `--mode server` 单独安装、服务文件互不残留 | 通过 |
| Ubuntu：`install.sh --update` 从 1.0.0 升到 1.4.2，配置/数据/密钥绑定保留、双服务自动重启 | 通过 |
| Windows：`install.ps1 -Update` 免服务更新，配置与绑定保留、旧二进制备份 | 通过 |
| 免 root：`install.sh --mode agent --no-service` 安装到 `~/serverinfo` + 用户 crontab 自启 | 通过 |
| Linux 与 Windows 产物架构、静态链接、`-dump` 指标抽样 | 通过 |

> 说明：Windows 计划任务注册需要管理员权限，本机测试以非管理员 `-NoService` 模式完成；
> 脚本已通过 PowerShell 语法解析，计划任务/防火墙代码为标准 `Register-ScheduledTask`/`New-NetFirewallRule` 调用。

### 本地联调

```bash
# 终端 1
go run ./cmd/server run -listen :8080 -data ./tmp/data -admin-token dev -dist ./dist -v
# 终端 2
TOKEN=$(go run ./cmd/server token create -data ./tmp/data -name dev -plain)
go run ./cmd/agent -server http://127.0.0.1:8080 -token "$TOKEN" -interval 5s
```

## 项目结构

```
cmd/server/           服务端入口（run / token 子命令）
cmd/agent/            Agent 入口（采集 + 签名上报 + 重试）
internal/protocol/    共享数据结构与 HMAC 签名算法
internal/collect/     平台采集：Linux(/proc, statfs) / Windows(API) / 其它占位
internal/server/      HTTP 路由、鉴权、存储、WebSocket、管理接口
internal/server/web/  内嵌前端（index.html / app.css / app.js / favicon.svg）
scripts/build.sh      交叉编译
scripts/install.sh    Linux 一键安装（both/agent/server）
scripts/install.ps1   Windows 一键安装（both/agent/server）
dist/                 预编译产物 + 安装脚本
```

运行期文件：

```
<data>/nodes.json     节点最新快照 + 历史（0644）
<data>/tokens.json    密钥（0600，含 secret，务必保护）
```

## 常见问题

**Agent 报 `HTTP 401: unknown agent key`**
密钥不在服务端：确认服务端 `-data` 目录正确，或重新生成密钥。运行中的服务端会自动重载 `tokens.json`。

**`bad signature` / `timestamp outside allowed window`**
密钥与 `-token` 不匹配，或机器时间偏差超过 5 分钟（`timedatectl` / `w32tm /resync` 校时）。

**`this key is already bound to another node`（403）**
同一密钥换了主机名/节点 ID。管理后台点“解绑”，或为新节点签发新密钥。

**`node id is already registered by another key`（409）**
该节点 ID 已属于其他密钥。删除旧节点，或给 Agent 指定 `-id`。

**网页没有节点**
看 Agent 日志、服务端防火墙/端口、`-server` 地址；跨机部署不要用 `127.0.0.1`。

**Windows 的 Swap**
Windows 无传统 swap，这里用“提交上限 − 物理内存”估算页面文件用量，属于近似值。

**WebSocket 连不上（退化为轮询）**
反向代理需要转发 `Upgrade`/`Connection` 头并关闭 buffering，见上方 Nginx 示例；
浏览器的 `ws/wss` 地址与页面同源，HTTPS 页面必须走 `wss`。

**历史数据会丢吗？**
默认每节点保留 240 个采样（3 秒上报约 12 分钟，5 秒约 20 分钟）；全局历史预算 128MB，
超出时自动淘汰最旧的样本，优先保留近期数据。

## 卸载

```bash
sudo bash install.sh --uninstall          # 保留数据
sudo bash install.sh --uninstall --purge  # 连数据一起删除
```

```powershell
.\install.ps1 -Uninstall -Purge
```

## License

MIT，见 [LICENSE](LICENSE)。
