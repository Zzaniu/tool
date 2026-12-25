# Redis Cache (V2)

基于 `github.com/redis/go-redis/v9` 的标准 Cache-Aside 缓存实现，支持单机、哨兵与 Redis Cluster（`redis.Cmdable`）。

导入路径：
- 接口与泛型辅助：`github.com/Zzaniu/tool/cache/v2`
- Redis 实现：`github.com/Zzaniu/tool/cache/v2/redis-cache`

## 核心特性

- **标准 Cache-Aside + `SetNX` 回源写回**：
  - 读路径只执行纯 `GET`（兼容只读从节点）；
  - 未命中经引用计数 `singleflight` 合并回源后使用 **`SetNX`** 写回（普通值与 `NotFound` 占位符均使用 `SetNX`），防止慢回源旧值或空占位覆盖并发 `Set` 写入的有效新值；
  - 主动更新走 `Set`（覆盖写 `SET`），删除直接执行 `DEL`（不合并 `Del` 请求）。
- **引用计数 Singleflight**：
  - 同 key 并发回源只触发一次 `loader`，写回选项（`Timeout`/`RandomTimeout`/`NotFoundTTL`）以首个进入 flight 的调用为准；
  - 单个调用方取消不会中断其他等待方，仅当所有等待方都取消或达到 `flightTimeout` 上限时才取消在途 `loader`；
  - 默认 `flightTimeout` 为 `30s`（保障 `loader` 始终可读取 `ctx.Deadline()`；通过单一超时源与 `finishOnce` 统一结果提交，确保同轮未主动取消的等待方拿到一致结果；达到超时时立即释放等待方返回 `context.DeadlineExceeded` 并允许同 key 启动新一轮回源）。若回源或写回恰好在超时临界点完成，以先提交的结果为准（同轮未主动取消的等待方始终拿到完全一致的结果）；写回前若已观察到取消/超时会跳过写回；若超时发生在 Redis 写命令已发往服务端之后，调用方收到超时也不能保证该命令未在服务端生效。**调用方责任**：等待方超时返回与 `loader` 实际退出是两个独立事件，`loader` 应将收到的 `ctx` 传给数据库或下游请求并在阻塞等待时响应取消（对不支持取消的操作需自行设置超时），否则同一 key 反复超时重试会持续累积后台阻塞协程。传入 `WithFlightTimeout(0)` 可显式关闭上限；
  - 自动恢复 `loader` panic，避免等待方死锁。
- **并发安全随机抖动**：使用 `math/rand/v2` 在 `[0, RandomTimeout)` 范围内附加随机过期时间，避免缓存雪崩。**实例级与调用级差异**：未在单次调用中显式传 `cache.WithRandomTimeout` 时，实例级默认抖动（默认 `90s` 或通过 `WithDefaultRandomTimeout` 配置）自动收敛在基础 TTL 的 `20%` 以内（例如基础 TTL 为 `5s`、实例级默认抖动为 `3s` 时，实际附加抖动 `< 1s`）；单次调用显式传 `cache.WithRandomTimeout(3*time.Second)` 时不受 20% 限制（附加 `< 3s`），显式传 `cache.WithRandomTimeout(0)` 可关闭抖动。
- **故障策略与默认告警**：
  - 回源成功后写回 Redis 失败：不丢弃已获取的数据，正常返回业务值并通过 `onError` 上报错误；
  - 读取 Redis 失败：默认直接返回错误防止 DB 雪崩，可通过 `WithFallbackOnCacheError(true)` 按实例或单次调用开启降级回源；
  - 未配置 `WithOnError` 时，默认使用标准库 `slog.Default().WarnContext` 输出告警（只记录错误，不打印业务 value）；传入 `WithOnError(nil)` 可显式关闭默认日志输出。注意 `onError` 由调用协程或延迟双删 worker 同步执行，回调内请勿阻塞等待当前缓存实例的 `Close`。
- **可选空值防穿透（`ErrNotFound`）**：
  - 默认关闭（`NotFoundTTL == 0`）。开启后 `loader` 返回 `cache.ErrNotFound` 时以 `SetNX` 写入短 TTL 空占位符（默认 `DefaultNotFoundPlaceholder`，可通过 `WithNotFoundPlaceholder` 自定义，传 `""` 禁用）。
  - 正常业务值原样明文存储；若写入值与占位符冲突，`Set` 返回 `cache.ErrPlaceholderConflict`，`Get` 跳过回写并通过 `onError` 上报。
- **结构化批量操作（Cluster 兼容）**：
  - `MGet` 返回 `map[string]cache.Item`，明确区分 `Hit()` / `Miss()` / `NotFound()`；自动去重、自动按 `batchSize` 分批，底层采用 Pipeline 兼容单机与 Redis Cluster。作为只读操作，任一 key/批次失败时返回 `(nil, err)`，防止调用方误用残缺结果。
  - `MDel(ctx, keys, opts...)` 接收切片参数，自动去重与分批删除，返回已确认删除的数量；中途某条命令失败时仍会统计本批其余已确认删除的数量并对执行成功的 key（含返回 0）投递延迟双删，网络异常导致结果未知时计数仅覆盖已确认部分。
- **可选异步延迟双删（小顶堆调度）与 `Close(ctx)` 生命周期**：
  - 延迟双删默认关闭（0 后台协程）。**强约束**：未在 `NewRedisCache` 显式开启 `WithDelayedDoubleDelete(delay > 0)` 时，单次 `Del`/`MDel` 传入正延迟 `cache.WithDeleteDelay(d)` 会直接返回 `cache.ErrDelayedDeleteDisabled`（不触碰 Redis）；延迟双删设有通用防误用上限 `cache.MaxDelayedDeleteDelay`（`30s`），单次传 `< 0` 或 `> 30s` 返回 `cache.ErrInvalidDelay`，实例级配置超过 `30s` 自动截断为 `30s`。开启后单次传 `cache.WithDeleteDelay(0)` 可跳过本次双删（不取消堆中已有任务）。
  - **调度与合并**：内部采用“单调度协程 + 索引小顶堆 + Worker 池”，支持单次动态延迟、堆内同 key 去重合并（正常等待取较晚时间，失败退避态由新删除直接覆盖并重置轮次；去重仅覆盖堆内条目）以及固定 `5ms` 内部微批合并窗口（绝不提前删，按 `batchSize` 打包走 Pipeline）。
  - **容量与重试**：`WithDelayedDeleteQueueSize`（默认 `1024`）按**堆中唯一 key 数量**计数；堆满时已有 key 仍可合并更新，超容新 key 非阻塞丢弃并回调 `onError` 上报 `cache.ErrDelayedQueueFull`（不影响首次 `MDel` 的删除计数）。默认开启保守重试（`WithDelayedDeleteMaxRetries` 默认 `3`，传入 `WithDelayedDeleteMaxRetries(0)` 可关闭重试；`WithDelayedDeleteRetryBackoff` 默认 `100ms`～`5s` 等抖动指数退避，仅在 `base > 0` 时生效，传 `0` 会忽略），仅最终重试耗尽或重试回填遇堆满时汇总回调 `onError`。
  - **写路径提示**：若业务写路径为“更新 DB → `Del`”且未开启延迟双删，在并发慢回源场景下，`Get` 的 `SetNX` 仍可能将旧值写回并驻留至 TTL 到期；此类写路径建议开启 `WithDelayedDoubleDelete(delay)` 或配置较短默认 TTL。
  - **`Close(ctx)` 排空与中止**：`Close(ctx)` 关闭当前缓存实例并排空关闭前已接收入堆的延迟双删任务及其后续重试（不关闭外部 `redis.Cmdable`）；与 `Close` 并发完成的首次删除撞上已关闭状态时会静默丢弃二次删除，如需完整排空请先**停止接收新写入 → 等待已在途的 `Del`/`MDel` 返回 → 再调用 `Close`**。`WithDelayedDeleteTimeout`（默认 `2s`）设置的是每次后台执行传入 `redis.Cmdable` 的上下文期限，底层网络读写是否遵守该期限取决于外部 `go-redis` 客户端配置（例如 `ContextTimeoutEnabled`、`ReadTimeout`/`WriteTimeout` 与客户端自身重试）。在每次执行均能于 `2s` 内返回的前提下，以示例延迟 `500ms`、默认最多重试 `3` 次为例，单批最坏耗时约 `9.2s` 外加微批等待（不含多批排队与回调耗时），请按停机预算为 `Close` 设置超时；若排空前 `ctx` 超时/取消，`Close` 会立即触发取消并返回 `ctx.Err()`（后台协程在 `batchCh` 关闭、在途 Redis 操作响应取消且同步 `onError` 返回后退出）。注意 `Close` 返回 `nil` 仅表示排空流程正常结束，期间已耗尽重试的失败任务仍通过 `onError` 上报。关闭后再次调用 `Get`/`Set`/`MGet`/`Del`/`MDel` 均直接返回 `cache.ErrClosed`。

## 使用示例

```go
import (
    "context"
    "log"
    "time"

    "github.com/Zzaniu/tool/cache/v2"
    redis_cache "github.com/Zzaniu/tool/cache/v2/redis-cache"
)

c := redis_cache.NewRedisCache(
    client,
    redis_cache.WithDefaultTimeout(redis_cache.OneHour),
    redis_cache.WithDefaultRandomTimeout(5*time.Minute),
    redis_cache.WithNotFoundTTL(30*time.Second),
    redis_cache.WithDelayedDoubleDelete(500*time.Millisecond),
    redis_cache.WithDelayedDeleteMaxRetries(3),
    redis_cache.WithOnError(func(ctx context.Context, err error) {
        log.Printf("cache non-fatal error: %v", err)
    }),
)
defer func() {
    // 5s 为停机等待预算示例；若遇到连续 Redis 超时可能提前中止排空并返回 ctx.Err()
    closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
    defer cancel()
    if err := c.Close(closeCtx); err != nil {
        log.Printf("cache close incomplete: %v", err)
    }
}()

// 单次删除（可按需覆盖本次延迟或传 0 跳过本次双删）
_, _ = c.Del(ctx, "user:1", cache.WithDeleteDelay(2*time.Second))
_, _ = c.MDel(ctx, []string{"user:1", "user:2"})

// 字符串读写
val, err := c.Get(ctx, "user:1", func(loadCtx context.Context) (string, error) {
    return queryDB(loadCtx, 1)
})

// 泛型 JSON 读写
user, err := cache.GetJSON(ctx, c, "user:json:1", func(loadCtx context.Context) (User, error) {
    return queryUserFromDB(loadCtx, 1)
})

// 批量读（区分命中 / 未命中 / NotFound）
items, err := c.MGet(ctx, "user:1", "user:2", "user:3")
for k, item := range items {
    switch {
    case item.Hit():
        // 使用 item.Value
    case item.NotFound():
        // 命中空占位，无需回源 DB
    case item.Miss():
        // 未命中缓存，按需回源
    }
}
```

## 从旧版 `cache` 升级注意事项

旧版 `github.com/Zzaniu/tool/cache` 与 `github.com/Zzaniu/tool/cache/redis-cache` 仍原位保留（已标记 `Deprecated`），便于老服务平滑过渡。将业务从旧版迁移到 V2 时，请注意以下事项：

1. **移除 `"-410"` 软删除哨兵**：V2 不再使用 `"-410"` 标记删除，而是直接执行 `DEL`，并将 `"-410"` 视为普通业务字符串。
2. **滚动升级期间的混跑风险**：若新旧版本服务**共用同一批 Redis key** 做不停机滚动发布，尚未下线的旧版实例调用 `Del`（或写冲突）时仍会写入存活 1 分钟的 `"-410"`；在发布期间至最后一台旧实例下线后的 1 分钟内，V2 实例读到该 key 会将 `"-410"` 作为普通业务值返回。
3. **推荐迁移方式**：
   - **推荐**：迁移至 V2 时在业务侧切换新的 key 前缀（例如由 `user:1` 改为 `v2:user:1`），彻底隔离新旧缓存，无任何滚动发布窗口风险；
   - **备选**：若必须复用原 key，建议在低峰期全量发布并在发布后清理受影响的旧缓存 key（或等待旧哨兵 1 分钟自然过期）。

## 验证

```sh
go test -count=10 ./cache/v2/...
go test -race -count=5 ./cache/v2/...
```

单元测试使用 `go-redis/v9` Hook 模拟命令执行，禁止连接真实 Redis。如需在本地回环 Redis 上运行集成测试：

```sh
REDIS_CACHE_TEST_ADDR=127.0.0.1:6379 go test -v ./cache/v2/redis-cache -run TestRedisCacheIntegration -count=1
```
