# GPT-Load 监控面板

包含订阅额度与重置倒计时、AccessKey 统计、网关与分组健康、整体用量趋势，以及按订阅账号剩余安全额度自动调整凭据权重与切换 Fast 模式的后台任务。除在「订阅额度」板块配置 Fast 模式策略与临界值外，Web 面板其余部分保持只读（设置 `AUTO_WEIGHT_ENABLED=false` 时全站保持纯只读），每 60 秒刷新一次，也可手动刷新。

## 本地启动

1. `cp .env.example .env`
2. 编辑 `.env`，填写 GPT-Load 地址、管理员 Key、自选的共享查看密码和会话密钥。可用 `openssl rand -hex 32` 生成会话密钥。
3. 使用 Go 1.25 或更新版本，运行下列命令并打开 `http://127.0.0.1:8080`。

   ```sh
   set -a
   . ./.env
   set +a
   go run .
   ```

## Docker

复制并填写 `.env` 后，运行 `docker compose up -d --pull always --no-build` 拉取并启动 GHCR 镜像。要从当前源码构建，运行 `docker compose up -d --build`。

Compose 默认绑定 `127.0.0.1:8080`，可用 `DASHBOARD_PORT` 调整宿主机端口。通过 HTTPS 反向代理提供访问时，请在 `.env` 设置 `COOKIE_SECURE=true`，并让代理保留原始 `Host` 请求头。

每次推送到 `main` 都会构建并发布 `ghcr.io/lizhian/gpt-load-monitor` 的 Linux amd64 和 arm64 镜像。发布会更新 `latest` 和北京时间的 `YYYYMMDD` 标签。同日再次发布会覆盖同一日期标签。

## 运行配置

| 变量 | 用途 |
| --- | --- |
| `GPT_LOAD_BASE_URL` | GPT-Load 服务地址，也用于面板的「主站」链接，例如 `https://gpt-load.example.com` |
| `GPT_LOAD_AUTH_KEY` | 仅由 Go 服务读取，用于调用 GPT-Load 管理接口 |
| `VIEWER_PASSWORD` | 看板的共享登录密码 |
| `SESSION_SECRET` | 保存查看会话的签名密钥，至少 32 个字符 |
| `COOKIE_SECURE` | HTTPS 部署设为 `true` |
| `ADDR` | Go 服务监听地址，本地默认 `127.0.0.1:8080`，Docker 内为 `:8080` |
| `AUTO_WEIGHT_ENABLED` | 是否启用自动调权与 Fast 模式切换（含页面在线修改），默认 `true`，设为 `false` 可保持全站纯只读 |
| `AUTO_WEIGHT_INTERVAL` | 自动调权与 Fast 模式巡检间隔，默认 `30m`，需为正数时长（如 `30m`、`1h`） |
| `FAST_MODE_CONFIG_FILE` | 可选，Fast 模式策略 JSON 持久化路径；Compose 默认挂载 `dashboard-data:/data` 并写入 `/data/fast-mode.json`，未设置时仅存内存 |

AccessKey 和整体用量共用顶部时间筛选，支持近 6 小时、近 12 小时、近 24 小时、今天、昨天、近 7 天和近 30 天，默认近 24 小时。今天和昨天按北京时间零点划分，其余范围滚动计算。

AccessKey 统计包含当前启用和停用的 Key，以及 GPT-Load 在所选范围的用量分布中返回的已删除 Key。

AccessKey 用量趋势默认显示估算费用，也可切换到请求数、Token 用量和缓存率。点击图例可显示或隐藏曲线。

模型用量排行按所选时段显示每百万 Token 估算费用和缓存命中率。费用按总 Token 折算，缓存命中率按缓存读取 Token 占全部输入 Token 的比例计算。命中率单独加载，同一范围和模型集合的结果可复用 2 分钟，表格标注实际统计时段。

模型用量排行显示平均输出速度（Token/秒）。看板从所选时段内最近最多 200 条用量完整、输出 Token 和耗时均为正数的成功请求中，按上游模型计算每条请求输出速度的平均值，并显示每个模型的样本数。总耗时包含等待、重试和推理。日志接口不可用或模型没有有效样本时显示「暂无」。

订阅额度从 GPT-Load 启用中的订阅分组拉取全部启用凭据所属的订阅账号，以最近一次观测快照为准，并展示各订阅账号当前生效的凭据权重。美元额度按同一周期内、可归属于同一订阅账号（含跨分组）的已计价消耗估算。倒计时到期时，剩余额度仍以上游下一次观测为准。

启用 `AUTO_WEIGHT_ENABLED` 后，服务启动时立即运行一次，之后每 `AUTO_WEIGHT_INTERVAL` 运行一次：优先取 `7d` 窗口的剩余安全额度，在每个启用订阅分组内按比例归一化，剩余安全额度最高者目标权重设为 `100`，其余按比例计算并钳位在 `[5, 100]`（超出安全线统一设为 `5`，算不出剩余安全额度或上游拉取失败时跳过），仅在目标权重与上游当前权重不一致时才写入。同一后台周期还会按当前配置的 Fast 模式策略管理含 `luna` / `terra` / `sol` 系列模型的启用订阅分组：`自动`（默认）在关联去重订阅账号的总剩余安全额度高于所设临界值（默认 `$100`，支持任意 `>= 0` 且最多两位小数）时开启 `service_tier = "priority"`、低于临界值时移除、等于或存在无法计算安全额度的账号时保持原状；`始终开启` 与 `始终关闭` 则直接强制对齐目标分组；页面「订阅额度」板块可在线配置策略并实时查看上游状态，保存后立即同步一次（配置可选通过 `FAST_MODE_CONFIG_FILE` 原子落盘持久化）。

运行 `go test ./...` 验证登录保护、上游部分失败处理、北京时间日界、额度及 AccessKey 计算、自动调权和 Fast 模式切换逻辑。
