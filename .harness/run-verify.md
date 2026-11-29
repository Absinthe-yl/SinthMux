# 运行、部署与验证入口

## 本机源码运行

仓库根目录运行 `make quickstart`：`scripts/quickstart.sh` 检查 Go、Node、npm、tmux、curl、nc 和端口，构建 Hub/Connector，安装 Web 依赖并启动三个进程。默认页面是 `http://127.0.0.1:5173`，Hub 监听 `127.0.0.1:8090`，日志写入 `.run/log/`。已有 `.env` 会被脚本加载；环境变量含义以 `internal/config/config.go` 为准。

## Docker 运行

`make docker-up` 调用 `scripts/docker-up.sh`，使用 `deploy/docker-compose.yml` 构建 PostgreSQL、Hub 和 Web。`deploy/Caddyfile` 将 `/api`、`/ws`、`/health`、安装与下载路径转给 Hub，其余路径作为 Web 静态资源。默认 Web 与 Hub 端口只绑定本机。首次初始化会把临时 Owner 用户令牌写入被 Git 忽略的 `deploy/.bootstrap-token`；数据库密码在 `deploy/.env.local`。设备代理不在 Compose 中，应在运行 tmux 的机器上安装。Hub 镜像会把 `deploy/bundles/`（Git 忽略，由 `scripts/build-tmux-bundles.sh` 在 Mac 上生成）中的随附 tmux 打包进 `/downloads`；目录为空也能构建。

公网接入需能访问的 HTTPS 入口和正确的 `SINTHMUX_PUBLIC_URL`，详见 `OPERATIONS.md` 的“公网部署”和 [`architecture.md`](architecture.md)。

服务器上没有其他 Web 服务时，可叠加 `deploy/docker-compose.public.yml`：Web 容器的 Caddy 改用 `deploy/Caddyfile.public` 监听 80/443 并自动申请 Let's Encrypt 证书，Hub 不再映射宿主机端口。`deploy/.env.local` 需设置 `SINTHMUX_SITE`（域名列表或公网 IP）和 `SINTHMUX_PUBLIC_URL`；仅用 IP 访问时还需 `SINTHMUX_ACME_PROFILE=shortlived`，Let's Encrypt 只给 IP 签 6 天短期证书，由 Caddy 自动续期。

```bash
./scripts/ensure-proxy-secret.sh deploy/.env.local
docker compose --env-file deploy/.env.local -f deploy/docker-compose.yml -f deploy/docker-compose.public.yml up -d --build
```

`ensure-proxy-secret.sh` 对既有环境文件幂等追加随机 `SINTHMUX_PROXY_SECRET`，不替换其他凭据。Compose 要求此项非空，同时传给 Hub 和 Web；Caddy 覆盖私有代理凭据及客户端 IP 头（`Caddyfile.public` 优先透传 EdgeOne 的 `EO-Connecting-IP`，直连回退 `{remote_host}`），Hub 验证后才按该 IP 限流。静态站点对 `/assets/*` 设一年不可变缓存，对 HTML 设 `Cache-Control: no-cache` 避免手机浏览器强缓存旧入口。未配置的源码直连模式、伪造或不合法代理头均回退实际连接地址。不要把此密钥写入访问日志。

同一台服务器上的其他站点（如项目官网）可共用这个 80/443 入口：Caddyfile.public 会导入 `SINTHMUX_EXTRA_SITES_DIR`（默认 `deploy/sites.d/`）下的 `*.caddy` 站点块，被代理的容器需加入 `deploy_default` 网络，详见 `deploy/sites.d/README.md`。

部署记录描述某次环境状态，改部署前以当前 Compose、Caddyfile 和运行环境为准。Login Broker 使用独立的 `deploy/login-broker.compose.yml`。

## 当前开发机的 GitHub 推送

这台 Mac 的系统 SOCKS 代理当前为 `127.0.0.1:7897`。遇到直接连接的 DNS 故障或 HTTP 代理的 TLS 中断时，已验证下面的命令可推送；`socks5h` 让域名由代理端解析，本次配合 `HTTP/1.1` 设置后推送成功：

```bash
git -c http.proxy=socks5h://127.0.0.1:7897 -c http.version=HTTP/1.1 push origin main
```

代理端口可能变化，重用前先用 `scutil --proxy` 查看 `SOCKSProxy`、`SOCKSPort` 和 `SOCKSEnable`。此设置仅作用于单次 Git 命令，不修改仓库或全局 Git 配置。若环境中设置了 `HTTPS_PROXY`/`https_proxy`，它们会覆盖 `-c http.proxy`，需在命令前加 `env -u HTTP_PROXY -u HTTPS_PROXY -u http_proxy -u https_proxy`。

## 验证矩阵

| 变更范围 | 优先命令或证据 |
| --- | --- |
| Go 模块 | `go test ./...`；相关包的 `*_test.go` |
| Web 类型 | `npm --prefix apps/web run typecheck` |
| Web 请求及输入回归 | `npm --prefix apps/web test`，不连接实际后端 |
| 账号生命周期与双模式浏览器回归 | `npm --prefix apps/web run test:browser`（含 `identity.browser.test.mjs` 与 `dual-mode.browser.test.mjs`）；需要可用 Chrome 与 playwright-core，非默认路径通过 `CHROME_BIN`、`PLAYWRIGHT_MODULE` 指定；接口均为内存模拟 |
| 代理限流及配置迁移 | `go test ./internal/auth ./internal/config`；不设置测试库时仅跑非数据库测试 |
| Go 与 Web 构建 | `make build` |
| 全仓基本检查 | `make test`，运行 Go 测试和 Web 类型检查 |
| PostgreSQL 认证链路 | 设置 `SINTHMUX_TEST_DATABASE_URL` 后运行 `go test ./internal/auth -run TestFormalStoreIntegration`；未设置时该测试会跳过 |
| tmux 命令链路 | `go test ./apps/connector`；本机未安装 tmux 时生命周期测试会跳过 |
| Protobuf 定义 | `make proto`，需 `protoc`；不验证当前 JSON 运行协议 |
| 浏览器到设备的端到端行为 | `tests/e2e/tier1.sh`（需 `SINTHMUX_TEST_DATABASE_URL`、tmux、`agent-browser`），见下文“第一档功能端到端测试”；套件未覆盖的交互仍需手动启动 Hub、Web、Connector 验证 |

## 协作检查

改动前按 `harness.md` 找到目标模块及调用链两端；改动后运行与变更范围匹配的检查，并记录跳过或缺失的外部依赖。新增模块、入口、协议消息或运行约束时更新相应 `.harness/` 文件和根索引。不要把尚未落地的设计写成当前行为。

## 第一档功能端到端测试

```bash
tests/e2e/tier1.sh             # 本机隔离：测试库 + Hub :18092 + Vite :15173 + 独立 HOME/tmux socket；协议检查 + 浏览器检查
BROWSER=0 tests/e2e/tier1.sh   # 只跑协议检查（featurecheck、stallcheck、termcheck、老设备代理兼容）
SINTHMUX_E2E_TOKEN=... go run ./tests/e2e/featurecheck -hub https://<hub> -device <名称> -skip U7 -restart 'systemctl --user restart sinthmux-connector'
```

- 运行时间较长（完整套件约 4–6 分钟），在会被中断的环境里用 `nohup` 放后台运行；被强行中断时 cleanup 不会执行，需手动清理 `/tmp/sme2e.*`、`tmux -L sme2e kill-server` 和 `git worktree prune`。
- 系统设置了 `HTTP_PROXY` 时，脚本已设置 `NO_PROXY=127.0.0.1,localhost`，否则 Go 客户端和 Vite 代理会把本机流量发给代理，得到 502。
- `.env` 中的开发 Connector 变量会被脚本 unset，测试设备只用各自的配对配置。
