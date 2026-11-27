# `yt-livehub`

面向多低配 VPS（1C1G 优化）的 YouTube RTMP 直播推流管理系统，采用单仓库极简三目录架构，包含中心控制端 `livehub` 与推流执行节点 `stream-agent`。

## 核心特性

- **直推不中转**：直接通过 `RTMP URL + Stream Key` 推流（不使用 YouTube OAuth），默认 `-c copy` 零转码；控制端绝不中转音视频流。
- **零防火墙配置**：`stream-agent` 仅监听 VPS 本机 `127.0.0.1:18080` + `Bearer Token` 鉴权，`livehub` 通过复用的 SSH 隧道（带 30s Keepalive）控制与巡检，无需开放公网端口。
- **一键 SSH 幂等部署**：仅面向 `linux/amd64`，通过 SFTP 自动上传 `stream-agent` 与静态 `ffmpeg`（SHA-256 一致自动跳过，配置/二进制无变化跳过重启实现零断流；有直播需重启时二次确认）。
- **稳定推流看护**：支持 `local_file` / `playlist` / `remote_url` 三类片源；具备 30s 无进度卡死看门狗、指数退避+抖动重连、连续快速失败熔断、主动停止绝不重连与进程组清理。
- **安全与防重**：强制管理登录鉴权；AES-256-GCM 加密存储 SSH 密码与 `Stream Key`；SQLite 部分唯一索引原子防止同一 `Stream Key` 跨节点并发互踢；5 秒双向对账巡检。

---

## 目录结构

```text
yt-livehub/
├── livehub/          # 控制端（API、内嵌 Web 页面、SQLite 加密存储、SSH 部署、双向巡检）
├── stream-agent/     # VPS 执行端（FFmpeg 封装、状态机、看门狗、本地 HTTP 接口）
│   └── bin/          # 放传给 VPS(linux/amd64) 的 2 个二进制：stream-agent 与 ffmpeg
├── protocol/         # 两端共用的状态枚举、接口结构与脱敏工具
├── docs/             # 产品需求文档
└── Makefile
```

---

## 快速开始

### 1. 准备上传给 VPS 的两个 `linux/amd64` 二进制

```bash
# 编译 linux/amd64 版 stream-agent，自动输出到 stream-agent/bin/stream-agent
make build-agent
```

然后将一份 **`linux/amd64` 静态编译版 `ffmpeg`** 拷贝到：

```text
stream-agent/bin/ffmpeg
```

> 静态版 `ffmpeg` 可从 [John Van Sickle FFmpeg Static Builds](https://johnvansickle.com/ffmpeg/) 或 [BtbN/FFmpeg-Builds](https://github.com/BtbN/FFmpeg-Builds/releases) 获取 `linux-amd64` 版本并解压出其中的 `ffmpeg` 文件即可。

### 2. 启动控制端 `livehub`

```bash
# 开发直接运行
make run

# 或编译为内嵌 Web 界面的单文件可执行程序
make build-hub
./livehub-bin
```

首次启动会自动在 `./data/` 生成加密主密钥 `master.key`、SQLite 数据库 `livehub.db`，并在终端打印一次随机生成的**管理员登录口令**。随后打开浏览器访问：

```text
http://127.0.0.1:8080
```

### 3. 使用流程

1. 在 **VPS 节点** 页面点击“添加 VPS 节点”（填 IP、SSH 端口、`root` 和密码/私钥），保存后点击 **部署**，`livehub` 会自动上传 `stream-agent` 与 `ffmpeg` 并启动 systemd 服务。
2. 在 **推流任务** 页面新建任务，选择目标 VPS、填写片源路径（可点“检测远端文件”确认存在性与编码兼容性）与 **YouTube 推流码（Stream Key）**。
3. 点击 **启动** 开始推流；如需换直播间推流码，先点击 **停止** -> **编辑** 填入新推流码 -> 再点击 **启动**。

---

## 环境变量配置

| 变量名 | 默认值 | 说明 |
| :--- | :--- | :--- |
| `LIVEHUB_LISTEN_ADDR` | `127.0.0.1:8080` | HTTP 监听地址；若监听 `0.0.0.0` 请务必前置 HTTPS 反向代理 |
| `LIVEHUB_DATA_DIR` | `./data` | SQLite 数据库与自动生成的 `master.key` 存放目录 |
| `LIVEHUB_MASTER_KEY` | （空） | 可选，32 字节 hex(64 字符) 或 base64 加密主密钥 |
| `LIVEHUB_ADMIN_PASSWORD` | （空） | 可选，设置后每次启动都会更新管理员登录口令 |
| `LIVEHUB_AGENT_BIN_DIR` | `./stream-agent/bin` | 待上传的 `stream-agent` 与 `ffmpeg` 所在目录 |
| `LIVEHUB_POLL_INTERVAL_SEC` | `5` | 节点健康与任务双向巡检间隔（秒，最小 2） |
| `LIVEHUB_LOG_LEVEL` | `info` | 日志级别：`debug` / `info` / `warn` / `error` |

---

## 安全与运维须知

- **备份主密钥**：默认 `data/master.key` 与 `data/livehub.db` 在同一目录；请将主密钥独立安全备份，丢失主密钥将无法解密已保存的 SSH 凭据与推流码。
- **FFmpeg 进程参数可见性**：推流时 RTMP 目标地址（含 `Stream Key`）位于 `ffmpeg` 命令行参数中，VPS 本地其他用户可通过 `ps` 看到；本系统面向个人独享 `root` VPS 场景。
- **Agent 异常退出清理**：正常停止由 `stream-agent` 向进程组发 `SIGTERM`/`SIGKILL` 清理；若 Agent 本身遭遇 `SIGKILL` 或 OOM，由 systemd 默认 `KillMode=control-group` 清理同 cgroup 内的 `ffmpeg` 子进程。
- **1C1G 推流建议**：保持默认 `-c copy` 零转码，片源建议预先封装为 **H.264 视频 + AAC 音频** 的 MP4/FLV（关键帧间隔 2–4 秒），即可在 1C1G 低配机器上以极低 CPU/内存稳定 24 小时推流。
