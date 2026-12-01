# `yt-livehub`

面向多低配 VPS（1C1G 优化）的 YouTube RTMP 直播推流管理系统，采用单仓库极简三目录架构，包含中心控制端 `livehub` 与推流执行节点 `stream-agent`。

## 核心特性

- **直推不中转**：直接通过 `RTMP URL + Stream Key` 推流（不使用 YouTube OAuth），默认 `-c copy` 零转码；控制端绝不中转音视频流。
- **零防火墙配置**：`stream-agent` 仅监听 VPS 本机 `127.0.0.1:18080` + `Bearer Token` 鉴权，`livehub` 通过复用的 SSH 隧道（带 30s Keepalive）控制与巡检，无需开放公网端口。
- **一键 SSH 幂等部署与自动更新检测**：面向 `linux/amd64` + `systemd` 的 `root` VPS；`stream-agent` 优先通过 SSH 管道 `gzip` 压缩流上传（不支持时回退并发 SFTP），`ffmpeg` 由目标 VPS 直接从 GitHub 下载静态版（已存在则跳过）；通过对比本机与节点运行的 `stream-agent` SHA-256 自动提示更新，配置/二进制无变化跳过重启实现零断流，有活跃直播需重启时二次确认。
- **四类片源与稳定推流看护**：支持 `local_file` / `playlist` / `remote_url` / `douyin` 四类片源；具备 30s 无进度卡死看门狗、指数退避+抖动重连、连续快速失败熔断、主动停止绝不重连与进程组清理。
- **抖音直播转播闭环**：支持 VPS 端直播间探测与全局 Cookie 配置；开播期间边推 YouTube 边滚动录播最近 1 小时视频，主播下播后可按策略直接停止、循环垫播最近录播或垫播指定 VPS 视频，并支持垫播期间自动检测重新开播并切回。
- **VPS 视频素材库**：按节点隔离管理 `/opt/yt-livehub/videos` 目录，支持实时进度本地上传、URL 远端直下、取消传输、素材删除及选中节点的实时磁盘剩余/总量展示。
- **安全、防重与场次归档**：强制管理登录鉴权；AES-256-GCM 加密存储 SSH 凭据、抖音 Cookie 与 `Stream Key`（任务列表支持按需解密显隐）；SQLite 部分唯一索引原子防止同一 `Stream Key` 跨节点并发互踢；运行过的任务停止后自动归档为「已完成」，可通过「复制」快速创建新场次；5 秒双向对账巡检。

---

## 目录结构

```text
yt-livehub/
├── livehub/          # 控制端（API、内嵌 Web 工作台、SQLite 加密存储、SSH 部署、素材管理、双向巡检）
│   └── bin/          # 本机编译产物：livehub（根目录软链接 ./hub 指向此处）
├── stream-agent/     # VPS 执行端（FFmpeg 封装、抖音转播/录播、状态机、看门狗、本地 HTTP 接口）
│   └── bin/          # 待部署至 VPS (linux/amd64) 的 stream-agent 二进制
├── protocol/         # 两端共用的独立版本号、状态枚举、抖音解析器、接口结构与脱敏工具
├── docs/             # 产品需求文档
└── Makefile
```

---

## 快速开始

### 1. 编译二进制

```bash
# 一键同时编译 linux/amd64 版 stream-agent 与本机版 livehub
make build

# 也可分别编译：
make build-agent   # 输出至 stream-agent/bin/stream-agent
make build-hub     # 输出至 livehub/bin/livehub，并创建根目录软链接 ./hub
```

> `ffmpeg` 无需提前放入本地目录：部署时由目标 VPS 直接从 GitHub 下载最新静态版（FFmpeg 9.0）并提取到 `/opt/yt-livehub/bin/ffmpeg`（已存在则自动跳过；目标 VPS 需具备 `curl` 或 `wget` 以及 `xz`）。

### 2. 启动控制端 `livehub`

```bash
# 直接运行编译产物
./hub

# 或开发模式下直接运行
make run
```

首次启动会自动在 `./data/` 生成加密主密钥 `master.key`、SQLite 数据库 `livehub.db`，并在终端打印一次随机生成的**管理员登录口令**。随后打开浏览器访问：

```text
http://127.0.0.1:8080
```

### 3. 使用流程

1. **添加并部署 VPS 节点**：在 **VPS 节点** 页面点击「添加 VPS 节点」（填写 IP、SSH 端口、`root` 和密码/私钥），保存后点击 **部署**，`livehub` 会自动在 VPS 端准备 `ffmpeg`、上传 `stream-agent` 并启动 `yt-stream-agent` systemd 服务。
2. **准备视频素材（可选）**：在 **视频素材** 页面选择目标 VPS，可直接本地上传或通过 URL 远端下载视频到 `/opt/yt-livehub/videos`（并实时查看传输进度与节点磁盘空间）。
3. **新建并启动推流任务**：在 **推流任务** 页面点击「新建任务」或「抖音转播」，选择目标 VPS、片源（本地文件可点「检测编码」，抖音直播间可点「VPS 检测直播间」）并填入 **YouTube 推流码（Stream Key）**，保存后点击 **启动**。如需在海外 VPS 处理抖音风控，可在顶栏「抖音设置」中配置全局 Cookie 与重开播检测间隔。
4. **结束场次与更换推流码**：运行过的任务点击 **停止** 后会自动归档为「已完成」（不可再次编辑或重启）。如需开新场次或更换直播间推流码，对历史任务点击 **复制** 即可一键复用节点与参数，填入新推流码后启动。

### 4. 常用开发命令

```bash
make build                                           # 编译 stream-agent + livehub
make build-css                                       # 使用 Tailwind CSS v4 重新编译前端样式
make test                                            # 运行全量单元测试（含 -race 竞态检测）
make clean                                           # 清理编译产物与 ./hub 软链接
make build HUB_VERSION=v0.1.0 AGENT_VERSION=v0.3.0   # 自定义双端独立版本号
```

---

## 环境变量配置

| 变量名 | 默认值 | 说明 |
| :--- | :--- | :--- |
| `LIVEHUB_LISTEN_ADDR` | `127.0.0.1:8080` | HTTP 监听地址；若监听 `0.0.0.0` 请务必前置 HTTPS 反向代理 |
| `LIVEHUB_DATA_DIR` | `./data` | SQLite 数据库与自动生成的 `master.key` 存放目录 |
| `LIVEHUB_MASTER_KEY` | （空） | 可选，32 字节 hex(64 字符) 或 base64 加密主密钥 |
| `LIVEHUB_ADMIN_PASSWORD` | （空） | 可选，设置后每次启动都会更新管理员登录口令 |
| `LIVEHUB_AGENT_BIN_DIR` | `./stream-agent/bin` | 待上传的 `stream-agent` 所在目录 |
| `LIVEHUB_FFMPEG_DOWNLOAD_URL` | `FFmpeg-Builds` 9.0 static | 可选，自定义 VPS 端下载 `ffmpeg` `.tar.xz` 的地址（默认 `FFmpeg-Builds/FFmpeg-Builds` 的 `ffmpeg-n9.0-latest-linux64-gpl-9.0.tar.xz`） |
| `LIVEHUB_POLL_INTERVAL_SEC` | `5` | 节点健康与任务双向巡检间隔（秒，最小 2） |
| `LIVEHUB_LOG_LEVEL` | `info` | 日志级别：`debug` / `info` / `warn` / `error` |

---

## 安全与运维须知

- **备份主密钥**：默认 `data/master.key` 与 `data/livehub.db` 在同一目录；请将主密钥独立安全备份，丢失主密钥将无法解密已保存的 SSH 凭据、抖音 Cookie 与推流码。
- **FFmpeg 进程参数可见性**：推流时 RTMP 目标地址（含 `Stream Key`）位于 `ffmpeg` 命令行参数中，VPS 本地其他用户可通过 `ps` 看到；本系统面向个人独享 `root` VPS 场景。
- **Agent 异常退出清理**：正常停止由 `stream-agent` 向进程组发 `SIGTERM`/`SIGKILL` 清理；若 Agent 本身遭遇 `SIGKILL` 或 OOM，由 systemd 默认 `KillMode=control-group` 清理同 cgroup 内的 `ffmpeg` 子进程。
- **1C1G 推流建议**：保持默认 `-c copy` 零转码，片源建议预先封装为 **H.264 视频 + AAC 音频** 的 MP4/FLV（关键帧间隔 2–4 秒），即可在 1C1G 低配机器上以极低 CPU/内存稳定 24 小时推流。
