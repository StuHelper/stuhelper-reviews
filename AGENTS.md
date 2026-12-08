# 工程约定

更新日期：2026-12-09。

遵循 [StuHelper 根仓工程约定](https://github.com/StuHelper/stuhelper/blob/develop/AGENTS.md)。本模块维护课程评价、导师评价、讨论身份、草稿、投票、追评与修订历史，独占 `reviews` PostgreSQL 18 schema。

## 专属边界与约束

- 代码按 `httpapi/ → 模块根包 Service → postgres/` 单向分层；数据层使用 `pgx/v5` + `sqlc` 与工作区标准迁移工具，跨模块事件使用 `stuhelper-platform` 标准 PG18 `UUIDv7` Outbox，不跨 schema 查表。
- 目录、资格、收藏和审核仅通过公开接口协作；公共内容实时核验学校准入、可见性与阅读风控，本人入口严格核验账号归属；常规受保护读接口在鉴权前置条件下支持 `private, no-cache` + 强 `ETag` 协商。
- 草稿上限、撤回重编窗口、统计阈值与评分展示规则全部纳入动态配置中心，禁止在代码中硬编码常量。
- 改接口先改 `contracts/reviews.openapi.json`，执行 `make generate` 生成服务端契约代码并同步 `@stuhelper/sdk`。

## 本地验证

- 正式检查设置 `GOWORK=off`；使用合成身份和教务记录运行 `make setup && bash scripts/check-with-postgres.sh`，在 [module.yaml](module.yaml) 的 `scenario_tests` 登记真实测试函数名。
