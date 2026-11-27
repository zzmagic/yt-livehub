# you asked

message time: 2026-11-27 09:21:54

我需要你写一个文档，产品描述，我将这个给antigravity去

---

# gemini response

# `yt-livehub` 产品需求与架构说明（PRD / Spec）

> 本文档面向 AI 编码助手与工程开发，用于指导 `yt-livehub` 项目的模块划分、SSH 自动化接入及推流执行逻辑实现。

---

## 1. 产品概述

`yt-livehub` 是一套面向多 VPS 节点的 YouTube 直播推流管理系统，采用**单一工程内聚架构**，内部包含中心控制端（`livehub`）与推流执行节点（`stream-agent`）。

* **推流方式**：直接通过 `RTMP URL` + `Stream Key` 推流，**不使用 YouTube OAuth**。
* **算力与性能策略**：针对 **1C1G** 等低配 VPS 场景优化，默认采用 `-c copy` 零转码方案，避免实时重编码导致的 CPU/内存过载；**控制端绝不中转音视频流**，仅负责任务调度、节点纳管、SSH 配置下发与状态汇总。
* **工程形态**：单仓库统一管理与构建，内部严格隔离 `livehub`（控制面）与 `stream-agent`（执行面）职责。

---

## 2. 核心架构与模块职责

### 2.1 `livehub`（中心控制端）
* **VPS 节点管理**：支持录入、编辑、删除与查看 VPS 节点信息（主机 IP/域名、SSH 端口、`root` 用户名与密码/凭据、备注标签、节点状态）。
* **SSH 自动化部署与配置**：添加或更新 VPS 时，通过 SSH 连接目标服务器，自动完成 `stream-agent` 部署/更新、配置文件写入及守护进程启动/重启。
* **推流任务编排与查询**：管理直播推流任务配置，下发启动/停止/更新指令，并汇总查询各节点与各推流通道的实时状态、重连计数与错误摘要。
* **安全与脱敏**：对存储的 VPS `root` 密码与 `Stream Key` 进行加密存储，在日志与界面展示中进行脱敏处理。

### 2.2 `stream-agent`（VPS 推流执行器）
* **推流全链路执行**：封装 `FFmpeg` 进程，负责推流任务的启动、停止、循环/参数控制与本地资源看护。
* **断线重连与状态机**：处理推流异常退出或网络波动导致的断流，按退避策略自动重连；维护明确的任务状态（如 `idle`、`starting`、`streaming`、`reconnecting`、`stopping`、`error`）与错误原因。
* **状态上报与查询响应**：向 `livehub` 提供/上报最新的节点健康度与各推流任务运行状态，支持 `livehub` 随时查询与展示。

---

## 3. 核心业务流程

### 3.1 添加 VPS 并自动配置 `stream-agent`
1. 用户在 `livehub` 中填写 VPS 连接参数（含 `root` 账号与密码）并保存节点。
2. `livehub` 校验凭据并建立 SSH 连接，检查目标机器环境（如 `ffmpeg` 可用性、工作目录）。
3. `livehub` 将对应架构的 `stream-agent` 二进制与节点配置写入目标 VPS，并启动/重启 `stream-agent` 服务。
4. `stream-agent` 启动后就绪，`livehub` 记录节点接入结果并开始跟踪其状态。

### 3.2 推流任务启停与状态查询
1. 用户在 `livehub` 创建或指定推流任务（绑定目标 VPS、片源、循环/流拷贝设置、`RTMP URL`、`Stream Key`）。
2. 用户触发启动或停止后，`livehub` 向对应节点下发控制指令。
3. `stream-agent` 在 VPS 本地执行 `FFmpeg` 启停与异常重连看护，并持续更新任务运行状态。
4. `livehub` 查询并展示各 VPS 节点状态与每路推流的实时状态、重连次数及最近报错。

---

## 4. 工程实现要求与约束

* **模块化与低耦合**：`livehub` 的 SSH 部署、任务调度、状态存储与 `stream-agent` 的进程看护、重连状态机应各自内聚、边界清晰，便于独立测试与维护。
* **防重复与容错**：同一 `Stream Key` 并发冲突应有明确提示或拦截；`FFmpeg` 主动停止不触发自动重连，异常退出按退避策略重连，避免高频无效拉起耗尽 1C1G 资源。
* **可观测性**：控制关键日志输出频率与大小，重点保留启动/停止事件、重连次数、断流原因与 SSH 部署结果，方便排查问题。

---

## 5. 给 AI 编码助手的交付建议

在当前仓库中按以下顺序推进实现：
1. 明确 `livehub` 与 `stream-agent` 的目录划分、数据模型与状态结构。
2. 实现 `stream-agent` 的 `FFmpeg` 进程管理、断线重连与状态查询/上报逻辑。
3. 实现 `livehub` 的 VPS 节点存储（含密码/Key 加密）、SSH 自动部署 `stream-agent` 以及任务调度与状态查询接口。

<ElicitationsGroup message="这份文档可以直接喂给 Antigravity 开工；如果想继续细化某一部分，可以点选：">
  <Elicitation label="细化 SSH 自动部署 stream-agent 的执行步骤" query="细化 yt-livehub 通过 SSH 连接 VPS root 密码自动部署与启动 stream-agent 的具体步骤与异常处理"/>
  <Elicitation label="细化 stream-agent 状态结构与查询接口" query="细化 stream-agent 维护推流状态、错误原因和重连次数的数据结构，以及供 yt-livehub 查询的接口设计"/>
  <Elicitation label="按此文档生成初始项目目录与代码骨架" query="按照这份 yt-livehub 产品描述文档，生成单工程内含 livehub 与 stream-agent 的目录结构和初始代码骨架"/>
</ElicitationsGroup>

---
Powered by [AI Exporter](https://saveai.net)