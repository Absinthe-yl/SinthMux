<div align="center">

<img src="apps/web/public/sinthmux-mark.png" alt="SinthMux" width="84" />

<h1>SinthMux</h1>

<p>把你各台机器上的 tmux 收进一个浏览器，关掉页面任务照跑，换台设备也能接着看。</p>

<p>
  <a href="#快速开始">快速开始</a> ·
  <a href="#工作原理">工作原理</a> ·
  <a href="OPERATIONS.md">运维与公网部署</a> ·
  <a href="harness.md">开发文档</a> ·
  <a href="https://github.com/Absinthe-yl/SinthMux/issues">Issues</a>
</p>

<img src="assets/workbench.png" alt="SinthMux 工作台界面" width="900" />

</div>

## 这是什么

如果你经常在公司电脑、家里台式机、云服务器之间切来切去，或者在远端挂着 Claude Code / Codex 这类长跑终端任务，SinthMux 做的事很简单：

- **关网页不丢现场**：会话托管在目标机器的 `tmux`（Windows 为 `psmux`）里，断网、合盖或换设备重新打开就能无缝接回，本机终端也能同时 attach。
- **不用开端口、不用配内网穿透**：在目标机器跑一条网页生成的一次性命令，设备代理会主动外连 Hub。
- **多设备、多空间管理**：支持 macOS、Linux 和 Windows；支持登录令牌与 GitHub 登录，按空间隔离设备并分配角色权限。
- **手机上也能盯进度**：支持 CLI 与聊天双视图一键切换，适配触屏输入与快捷键栏，支持文件直传回填路径、终端输出导出和会话提醒。

<table>
  <tr>
    <td width="60%" align="center" valign="middle">
      <img src="assets/chat-mode.jpg" alt="聊天视图模式" width="400" />
      <br />
      <sub>CLI / 聊天双视图，像对话一样驱动远端 Agent</sub>
    </td>
    <td width="40%" align="center" valign="middle">
      <img src="assets/mobile.jpg" alt="移动端界面" width="215" />
      <br />
      <sub>手机浏览器随时查看与操作</sub>
    </td>
  </tr>
  <tr>
    <td colspan="2" align="center">
      <img src="assets/add-device.png" alt="一条命令接入设备" width="760" />
      <br />
      <sub>网页生成一次性接入命令，设备代理主动外连</sub>
    </td>
  </tr>
</table>

## 快速开始

需要 `git`、`docker compose`、`curl`、`openssl`：

```bash
git clone https://github.com/Absinthe-yl/SinthMux.git
cd SinthMux
./scripts/docker-up.sh
```

1. 浏览器打开 [http://127.0.0.1:5173](http://127.0.0.1:5173)，用 `cat deploy/.bootstrap-token` 输出的初始令牌登录（24 小时有效，登录后建议在「登录令牌」里新建常用令牌）。
2. 点击 **添加设备**，把生成的接入命令复制到目标机器执行。
3. 设备上线后，直接新建或进入已有会话。

> 源码单机运行：`make quickstart`（需 Go 1.25+、Node.js 20+）。公网多设备部署与 HTTPS 配置见 [OPERATIONS.md](OPERATIONS.md)。

## 工作原理

<p align="center">
  <img src="assets/architecture.svg" alt="SinthMux 架构图" width="900" />
</p>

Connector 运行在目标机器上，主动向 Hub 建立长连接，因此设备不需要公网 IP 或入站端口。浏览器进入终端时签发短期一次性票据，断线后自动重新附着到原会话。

> **说明**：Hub 作为可信中继转发终端数据，当前不提供端到端加密。

## 常见问题

<details>
<summary>支持哪些系统？</summary>

macOS 11+、Linux、Windows 10 1809+ / Windows 11（x86-64 与 ARM64）。Windows 端使用 `psmux`，需 3.4.0 及以上版本。

</details>

<details>
<summary>关掉网页会中断正在跑的任务吗？</summary>

不会。进程运行在目标机器的 `tmux` / `psmux` 会话里，重新打开网页或直接在本机终端 attach 都可以继续。

</details>

<details>
<summary>忘了登录令牌怎么办？</summary>

部署者在服务端执行 `./scripts/recovery-token.sh` 可签发一个 24 小时有效的恢复令牌。更多运维操作（删除空间、升级设备代理等）见 [OPERATIONS.md](OPERATIONS.md)。

</details>

## 开发

Hub 与设备代理使用 Go，前端为 React + TypeScript + xterm.js，架构与调用链见 [harness.md](harness.md)。

```bash
make test   # Go 测试 + Web 类型检查（设置 SINTHMUX_TEST_DATABASE_URL 可跑 PG 集成测试）
make build  # 生产构建
```
