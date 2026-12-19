# Safe Goroutine (V2)

导入路径：`github.com/Zzaniu/tool/safe-goroutine/v2`

面向 Go 并发任务的极简 **fail-fast** 任务组，内置并发度限流、Panic 堆栈恢复与安全的取消传播机制。

## 核心特性

- **极简两段式 API**：`New(ctx, opts...)` → `Go(fn)` / `TryGo(fn)` → `Wait()`，另提供一行式便捷方法 `Run(ctx, tasks, opts...)`。
- **任务感知取消**：每个任务签名为 `func(ctx context.Context) error`，任一任务出错或 panic 时**立即取消组内 `ctx`**，尚未启动的排队任务直接跳过不再执行。
- **并发度控制**：默认并发度 `10`（防协程暴涨，去掉旧版 500 硬上限），支持 `WithLimit(n)` 自定义并发度与 `WithUnlimited()` 不限流；每个任务仅起 1 个协程，无冗余嵌套协程与无缓冲 channel 泄漏。
- **结构化 Panic 恢复**：捕获任务中的 panic 并包装为 `*PanicError`（保留 `Value` 与完整 `debug.Stack()`），若 panic 值为 `error` 支持 `errors.Is` / `errors.As`。
- **安全退出语义与可选快速返回**：
  - **默认（类似 `errgroup`）**：首个错误立刻取消 `ctx`，`Wait()` 等待所有已启动任务安全退出后再返回，保证返回后后台零残留任务。
  - **可选 `WithDetachedFailFast()`**：针对极少数不响应 `ctx` 的第三方黑盒任务，全部任务成功时返回 `nil`；首个任务出错或父 `ctx` 取消/超时时 `Wait()` 立即返回对应错误。**前提与风险**：该模式依赖后台任务最终会自行退出才能释放其协程与等待辅助协程；若任务永久阻塞，这些协程将持续占用资源，且调用方需确保后台任务不会访问 `Wait()` 返回后立即关闭或释放的资源。
- **边界安全与一次性约束**：每个 `Group` 仅限使用一次，请在调用 `Wait()` 之前提交全部任务（`Wait()` 后调用 `Go` 会静默跳过，若需确认是否提交成功请使用 `TryGo` 并检查返回值）。`New(nil)` 自动兜底 `context.Background()`；`Go(nil)` 安全忽略；`Wait()` 幂等可重复调用。

## 使用示例

```go
import (
    "context"
    "errors"
    "log"

    safe_goroutine "github.com/Zzaniu/tool/safe-goroutine/v2"
)

// 1. 流式提交（每个 Group 仅使用一次，默认最大并发度 10；需确认是否提交成功请用 g.TryGo）
g := safe_goroutine.New(ctx, safe_goroutine.WithLimit(5))
for _, id := range ids {
    id := id
    g.Go(func(ctx context.Context) error {
        return fetchItem(ctx, id)
    })
}
if err := g.Wait(); err != nil {
    var panicErr *safe_goroutine.PanicError
    if errors.As(err, &panicErr) {
        log.Printf("task panicked: %v\n%s", panicErr.Value, panicErr.Stack)
    }
    return err
}

// 2. 一行运行固定任务列表
err := safe_goroutine.Run(ctx, []safe_goroutine.Task{
    func(ctx context.Context) error { return loadUser(ctx) },
    func(ctx context.Context) error { return loadOrder(ctx) },
})
```

## 从旧版 `safe-goroutine` 迁移

| 能力 | 旧版 `safe-goroutine`（Deprecated） | 新版 `safe-goroutine/v2` |
| --- | --- | --- |
| 任务签名 | `func() error`（无法响应取消） | `func(ctx context.Context) error` |
| 调用方式 | `Add` → `Do` → `Wait`（误用会 panic） | `Go` / `TryGo` → `Wait`（或 `Run`，幂等安全） |
| 并发度限制 | 默认 10，硬上限截断 500 | 默认 10，无 500 硬上限，支持 `WithLimit` / `WithUnlimited` |
| Panic 恢复 | 仅字符串 error | 结构化 `*PanicError`（含 `Value` + 完整堆栈 + `Unwrap`） |
| 取消退出语义 | `Wait()` 仅等外层退出 | 默认等所有已启动任务收尾；可选 `WithDetachedFailFast()` |

## 验证

```sh
go test -count=10 ./safe-goroutine/...
go test -race -count=5 ./safe-goroutine/...
```
