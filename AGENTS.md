# 工程约定

更新日期：2026-12-09。

遵循 [StuHelper 根仓工程约定](https://github.com/StuHelper/stuhelper/blob/develop/AGENTS.md)。本模块维护课程评价、导师评价、五维评分汇总、讨论身份、草稿、赞踩投票、追评与修订历史，独占 `reviews` PostgreSQL 18 schema。

## 职责与技术约束

- 代码按 `httpapi/ → 根包 Service → postgres/` 单向调用；数据层使用 `pgx/v5` + `sqlc` 与统一迁移工具，跨模块事件复用 `stuhelper-platform` 的 PostgreSQL 18 `UUIDv7` Outbox，禁止跨 schema 直接查表。
- 课程目录、资格校验、收藏和审核只通过公开接口调用；评价读接口每次实时校验学校准入、内容可见状态和阅读风控配额，支持 `private, no-cache` 与基于 `revision` 的强 `ETag` 协商。
- 草稿数量上限、撤回重编窗口、评分统计阈值和展示文案统一在后台配置中心管理，不在源码中写死常量。
- 修改接口时先改 `contracts/reviews.openapi.json`，执行 `make generate` 生成服务端代码并同步更新 `@stuhelper/sdk`。

## 本地验证

- 正式检查设置 `GOWORK=off`；使用合成身份和选课记录运行 `make setup && bash scripts/check-with-postgres.sh`，并在 [module.yaml](module.yaml) 的 `scenario_tests` 登记真实测试函数名。
