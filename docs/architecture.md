# 架构与改动入口

监控台是单进程 Go 服务。浏览器只连接监控台，管理员凭据留在服务端。部署、字段和算法约定见 [README](../README.md) 和 [领域术语表](../GLOSSARY.md)。维护记录见 [决策](decisions.md) 和 [任务池](progress.md)。

## 依赖与数据流

下图的箭头表示调用。并行分支在同一请求或后台周期内汇合。

```text
浏览器 → 同源 HTTP → 会话校验 → 只读 GET / 受开关保护的写操作
  GET dashboard → 健康 ────────→ 用量的分组名
                → 并发
                → 订阅快照 → Fast 状态、相对费用
                → 用量 ────────→ 历史 AccessKey 合并 → 分 Key 用量
                       └──────→ 日志采样 → 模型路由、输出速度
  GET model-cache-rates → 分时段批次 → 按模型用量摘要
  PUT fast-mode → 保存 → 订阅快照或仅目标分组 → 同步 → 回读状态
  PUT reset-credit-policy → 保存 → 取消旧扫描和排队请求 → 非手动时立即扫描
  GET model-detect / PUT config / POST run → 检测状态、排程或手动执行

启动 → 环境与文件 → 组装 HTTP 与管理客户端 → 监听成功 → 可写时启动后台任务
  调权 → 订阅快照 → 分组权重计划 → 变更写入 → 同周期 Fast 同步
  用卡 → 清单身份关联 → 选择就绪目标 → 续扫、确认或刷新复核 → 幂等消费 → 同账号刷新
  检测 → 加载指纹库 → 专用 AccessKey → lmfpd → 停用 Key → 历史与指纹漂移
退出 → 取消请求与后台任务 → 并行等待 HTTP 关闭、任务退出及检测收尾
```

## 生产包依赖

Go 编译器检查导入环，[边界测试](../architecture_test.go) 检查直接依赖、适配器与环境读取。根包负责装配、调度、持久化和 HTTP。包间允许的直接依赖如下。

```text
internal/period        → 无内部依赖
internal/usage         → period
internal/subscription  → period, usage
internal/fastmode      → subscription, jsondoc
internal/detection     → period
internal/jsondoc       → 无内部依赖
internal/gptload       → jsondoc, period, subscription, usage
internal/fingerprint   → detection, Dubias SDK
```

安装[本地检查依赖](../README.md#本地检查)后，在仓库根目录运行 `node scripts/dependencies.mjs`。它用 go list 和浏览器测试的同一份导入图输出当前源码的完整内部邻接表，包含本地未提交的改动。箭头指向依赖项，∅ 表示无内部依赖。此图不含测试代码、第三方库和仅用于类型检查的 JSDoc 引用。仅检查 Go 的外部模块版本可用 `go list -m all`。

生产前端全部开启 strict 和 checkJs。前端由 [dashboard.js](../web/assets/dashboard.js) 组装。[模块测试](../web/tests/architecture.test.js) 读取模板中的模块入口并遍历所有子目录的导入，检查可达性、环、浏览器副作用和静态控件引用。用量、健康、额度与 AccessKey 各自渲染只读快照。策略与模型检测通过 DashboardData 的保存操作提交修改。

## 所有权与契约

| 改动入口 | 唯一所有者与有效期 | 不变量 |
| --- | --- | --- |
| 启动、会话和权限 | `main.go` 传入 os.Getenv，`config.go` 独占变量名与解析，`viewer.go` 持有会话材料和限流窗口，`api.go` 注册路由 | 登录、退出、首页、静态资源、健康检查与 API 规则分离。写操作先鉴权再判断只读。 |
| 配置 | `state_file.go` 统一文档，`policyStore` 原子发布两种值策略及各自的失效通知，`modelDetectStore` 管理检测记录 | 兼容旧路径。配置和缓存路径由 `config.go` 解析，可写时检查冲突。数据校验通过且落盘成功才可见，缺省和零值有不同语义。 |
| JSON 输入 | `internal/jsondoc` 为策略请求、配置文件、价格字典与管理响应检查字段身份 | 结构体字段按标准库别名匹配，字典按精确键匹配。策略和文件拒绝未知字段，管理响应允许扩展。 |
| 管理接口 | `internal/gptload.Client` 统一请求、认证和 8 个共享请求槽，`response.go` 判定响应格式、状态与数据，`batch.go` 限制每批工作协程数量 | 禁止重定向，8 秒超时，管理信封与错误信息不透传。 |
| 看板 | `dashboard.go` 每次请求组装 dashboardResponse | 各区独立失败。日志采样和历史 Key 查询无需等待分组名。健康、历史 Key 或日志降级不影响其他可用数据。 |
| 用量 | `internal/period` 的 Preset、Span 和 `internal/usage` 的 Report、Summary | 模板按时段输出自然日偏移或滚动小时数。前端仅将时段名称用于标识，图表与缓存读取边界信息。金额按纳美元字符串传输，未定价、缺失和零值分开。 |
| 缓存命中率 | `rankings.js` 选择模型和显示统计时段，`model_cache.go` 的 Rates 每种时段一个批次、2 个独立请求槽 | 时段、模型集、自然日一致才能复用。2 分钟 TTL，3 秒预算，查看者切换时段不取消共享工作。 |
| 订阅账号 | `quota.go` 读取数据，`internal/subscription` 的 Aggregate 在单次快照内关联账号 | 计价可包含停用凭据，展示与写入只使用启用成员。按渠道和邮箱去重，缺邮箱用凭据 ID。`CredentialWindow` 接收上游观测，`Window` 持有独立的本地价格和安全线。 |
| 调权与 Fast | `Snapshot.WeightUpdates` 规划写入，`subscriptionManager` 协调写入、巡检与两类错误，`internal/fastmode` 负责策略判断、目标与覆盖规则 | 按分组计算权重，Fast 按目标分组跨组去重。未知金额和已耗尽分别处理。 |
| 用卡 | `subscription.CreditPolicy` 判断触发条件，`resetCreditRunner` 独占扫描、报告和内存重试表，`credit_accounts.go` 在每轮关联清单、刷新和未决操作的身份 | 只对启用且就绪的 Codex/Claude 订阅生效。不确定结果沿用原凭据、分组和幂等键。扫描中断时，未完成账号的账号键和成员编号只在进程内保留，用于恢复顺序。每轮根据新清单确定资格。 |
| 检测 | `internal/detection` 负责配置、窗口与历史，`model_detect.go` 持有执行权，`detectionKey` 独占启停，`internal/fingerprint` 对接 SDK | 按北京时间排程。明文只用于本次探测，文件仅含配置、ID 和最近 30 条记录。 |
| 页面 | `page.go` 将公开默认值与边界传给 `web/index.html`，登录模板和 `web/assets/` 随 Go 二进制嵌入 | `api.js` 统一处理七个同源接口。浏览器端接口类型由 `web_contract_test.go` 从 Go 结构生成，使用 `go generate .` 更新。`dom.js` 创建文本节点，`format.js` 管理数值和金额，`time.js` 管理北京日期和分桶。模块受同源 CSP 保护，动态文本用 DOM 文本节点。保留键盘、读屏、触控、缩减动画和时段切换。 |
| 分区展示 | `section.js` 管理更新时间、观测时间与旧值提示，`quota.js` 和 `health.js` 只读各自快照 | 观测过期不重算上游额度。周窗口标签只影响显示，不能用作自动用卡的依据。 |
| 趋势图 | `chart.js` 绘制画布和网格，`usage-trend.js` 计算请求分桶和明细 | 缩放上限为 2 倍。键盘可覆盖静止指针的悬停状态。读屏数据、检查文字与图形使用相同分桶。 |
| AccessKey 展示 | `access-key-data.js` 只做序列和指标投影，`access-key-trend.js` 持有图例、颜色、触控和键盘状态，`access-keys.js` 管理排序表格 | 以分桶起点对齐曲线，断点和零分开，回退行只进表格。按表头 aria-sort 和原始纳美元排序。单行失败仅复用上次表格数值，名称和删除状态由新行决定。 |
| 页面入口 | `dashboard.js` 组装模块、控制刷新与 URL 时段，`usage.js` 汇总展示用量和模型路由，`cost.js` 持有两处费用偏好 | 新鲜的额度比例适用于所有时段。切换人民币只更新相对费用，不替换表格、图表。 |
| 浏览器状态 | 每个标签页的 `DashboardData` 管理服务器状态和按时段缓存。`policy-form.js` 管理控件草稿，`strategies.js` 和 `model-detect.js` 负责各自的表单、反馈与交互 | 仅费用偏好进 localStorage。URL 保存时段，分区失败保留旧数据并提示。 |

## 出错时从哪里查

| 现象 | 判定与后续动作 | 回归入口 |
| --- | --- | --- |
| 未登录、只读或表单被拒绝 | `api.go` 先校验会话再限制写操作。配置格式及业务输入错误返回 400，未登录返回 401，只读写入返回 403。 | [API 权限与输入](../api_test.go) |
| 保存失败或提示同步失败 | 落盘失败返回 500 并保留旧值。保存后同步失败返回 200 和 `sync_error`，读取已提交的最新状态。原始文件错误只进入服务日志。 | [持久化](../state_file_test.go)、[浏览器状态](../web/tests/dashboard-data.test.js) |
| 看板某区数据缺失 | `dashboard.go` 按数据源记录失败，各分区单独返回错误。前端按分区保留可用旧值，保留时间戳，避免把失败解释为零。 | [分区降级](../dashboard_test.go)、[展示](../web/tests/sections.test.js) |
| 用卡失败 | 管理客户端只提供受控结果。运行器区分未发送、未决、明确拒绝与授权失败。查找服务日志中的分组和凭据编号。同一未决操作不得因重试更换幂等键。 | [回执](../internal/gptload/response_test.go)、[重试与冷却](../reset_credits_test.go) |
| 检测失败 | 区分指纹库、专用 Key、探测和历史写入。对照看板记录及服务日志，避免记录或回传密钥、原始探测错误与响应正文。 | [生命周期与脱敏](../model_detect_test.go) |

## 技术选择

Go 1.25 标准库提供 HTTP、模板、JSON、并发、文件和测试设施。Dubias Go SDK 用于检测，压缩库是其间接依赖。可能重名的未建路径交给同一存储卷辨别，使用标准库 os.Root 限制临时目录访问。前端原生 DOM、Canvas、CSS 变量与容器查询，运行时无需 Node、CDN 或额外数据库。Compose 将数据卷挂到非 root 容器的 `/data`，发布目标为 Linux amd64 和 arm64。

同一需求涉及多个入口时，先读本表对应行、相关契约测试和 [决策记录](decisions.md)。改动后核查调用方、并发取消、错误可见性、敏感字段与 Docker 构建上下文。
