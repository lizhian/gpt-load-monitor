# 在监控台并行开发

- 划分任务时，先按[状态所有权](docs/architecture.md#所有权与契约)确定写入者。运行 `node scripts/dependencies.mjs` 查看当前 Go 包和浏览器模块的直接依赖。共享接口由一个改动负责同步生产者、消费者与契约测试。
- 涉及订阅账号、凭据、额度或重置卡时核对[术语](GLOSSARY.md)和[业务规则](README.md)。改动持久化、重试、调度或密钥生命周期前查[架构决策](docs/decisions.md)。验证写操作使用本地替身。
- 变更浏览器使用的 Go JSON 字段时运行 `go generate .`，提交更新后的 `web/contract.d.ts`。网页由 Go 直接嵌入，生产环境没有打包步骤。
- 纯 Go 规则可以独立运行对应包的 `go test`。跨模块改动按[本地检查](README.md#本地检查)准备依赖并执行 `scripts/check`，覆盖竞态、类型、依赖边界与真实页面。
- 继续架构治理时，查看[任务池与待确认事项](docs/progress.md)，将新的行为证据、验证结果和剩余风险记回对应条目。
