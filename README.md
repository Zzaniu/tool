# tool

Some of the Go tools.

## 升级说明（`v0.2.5` → `v0.2.7+`）

若旧项目从 `v0.2.5` 或更早版本升级本仓库，请注意以下破坏性变更及迁移方式：

### 1. Redis 客户端依赖统一升级为 `go-redis/v9`
- 依赖路径由 `github.com/go-redis/redis/v8` 切换为 **`github.com/redis/go-redis/v9`**。
- 受影响的现有构造函数（需将传入的客户端同步升级为 `v9`）：
  - `github.com/Zzaniu/tool/cache/redis-cache`：`NewRedisCache(client redis.Cmdable)`（旧版已标 `Deprecated`，建议迁移至 `cache/v2/redis-cache`）
  - `github.com/Zzaniu/tool/distributed-lock/redis-lock`：`NewRedisLock`、`NewRedisLockWithContext`、`NewManagedRedisLock`（参数由 `v8.*redis.Client` 变为 `v9.*redis.Client`）

### 2. 新增 V2 推荐包（旧版保留兼容并标 `Deprecated`）
- **缓存**：推荐迁移至 `github.com/Zzaniu/tool/cache/v2` 与 `github.com/Zzaniu/tool/cache/v2/redis-cache`（详见 [cache/v2/redis-cache/README.md](cache/v2/redis-cache/README.md) 中的旧版迁移注意事项）。
- **并发任务组**：推荐迁移至 `github.com/Zzaniu/tool/safe-goroutine/v2`（详见 [safe-goroutine/v2/README.md](safe-goroutine/v2/README.md) 中的迁移对照表）。

### 3. 已删除包及替代方案
以下冗余或存在设计缺陷的旧包已移除，请按对应标准方案替换：
- **`arc-chan`**：改用 Go 标准库 `sync.WaitGroup` + `context.Context`。
- **`safemap`**：固定容量场景改用带锁原生 `map`（`lru` 已内置解绑）；超大临时 `map` 按需定期整表重建替换。
- **`timex`**：改用 Go 标准库 `time` 包。
