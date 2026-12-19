// Package safe_goroutine 提供 fail-fast、带并发度控制与 panic 恢复的并发任务组。
package safe_goroutine

import (
    "context"
    "fmt"
    "runtime/debug"
    "sync"
)

const defaultLimit = 10

// PanicError 包装任务执行期间捕获的 panic 值及完整调用栈。
type PanicError struct {
    Value any
    Stack []byte
}

func (e *PanicError) Error() string {
    return fmt.Sprintf("safe_goroutine: task panicked: %v\n%s", e.Value, e.Stack)
}

// Unwrap 在 panic 值本身为 error 时返回该底层错误，便于使用 errors.Is / errors.As 判断。
func (e *PanicError) Unwrap() error {
    if err, ok := e.Value.(error); ok {
        return err
    }
    return nil
}

// Task 是并发任务组的执行函数，接收派生的组级 context 以响应取消或超时。
type Task func(ctx context.Context) error

// Option 用于配置 Group 实例。
type Option func(*config)

type config struct {
    limit            int
    detachedFailFast bool
}

// WithLimit 设置最大并发协程数；n > 0 时按 n 限流（不设硬上限），n <= 0 表示不限制并发度。
func WithLimit(n int) Option {
    return func(c *config) {
        if n <= 0 {
            c.limit = 0
            return
        }
        c.limit = n
    }
}

// WithUnlimited 关闭并发度限制。
func WithUnlimited() Option {
    return func(c *config) {
        c.limit = 0
    }
}

// WithDetachedFailFast 开启快速返回模式：
// 当首个任务返回错误、panic 或父 context 取消时，Wait() 立即返回错误，
// 不等待未响应 context 的在途慢任务退出（后台慢任务跑完后自行退出不泄漏）。
// 使用该选项时，调用方需确保在途任务不会访问 Wait() 返回后立即关闭或释放的资源。
func WithDetachedFailFast() Option {
    return func(c *config) {
        c.detachedFailFast = true
    }
}

// Group 管理一组关联的并发任务，采用 fail-fast 语义：
// 任一任务返回非 nil 错误或发生 panic 时，立即取消组内 context，跳过尚未启动的排队任务，并返回首个错误。
type Group struct {
    parentCtx        context.Context
    ctx              context.Context
    cancel           context.CancelFunc
    sem              chan struct{}
    detachedFailFast bool

    mu        sync.Mutex
    waited    bool
    submitted bool
    wg        sync.WaitGroup

    errMu    sync.Mutex
    err      error
    failedCh chan struct{}

    waitOnce sync.Once
    waitErr  error
}

// New 创建一个并发任务组。默认最大并发度为 10，可通过 WithLimit / WithUnlimited 调整。
// 传入 nil context 时自动兜底为 context.Background()。
func New(ctx context.Context, opts ...Option) *Group {
    if ctx == nil {
        ctx = context.Background()
    }
    cfg := config{
        limit: defaultLimit,
    }
    for _, opt := range opts {
        if opt != nil {
            opt(&cfg)
        }
    }

    derivedCtx, cancel := context.WithCancel(ctx)
    g := &Group{
        parentCtx:        ctx,
        ctx:              derivedCtx,
        cancel:           cancel,
        detachedFailFast: cfg.detachedFailFast,
        failedCh:         make(chan struct{}),
    }
    if cfg.limit > 0 {
        g.sem = make(chan struct{}, cfg.limit)
    }
    return g
}

// Run 创建任务组、依次提交全部任务并等待执行结果。
func Run(ctx context.Context, tasks []Task, opts ...Option) error {
    g := New(ctx, opts...)
    for _, fn := range tasks {
        g.Go(fn)
    }
    return g.Wait()
}

// Context 返回组内派生的 context；在首个任务失败、panic、父 context 取消或 Wait 完成后会被取消。
func (g *Group) Context() context.Context {
    return g.ctx
}

// Go 提交一个任务到任务组执行。
// 若配置了并发限制，在无空位时阻塞等待，直到获得空位或组内 context 取消。
// 所有任务应在调用 Wait() 之前提交；传入 nil 任务或组已进入 Wait() 时安全忽略。
func (g *Group) Go(fn Task) {
    if fn == nil {
        return
    }
    if g.isWaited() {
        return
    }
    if err := g.ctx.Err(); err != nil {
        g.markSkippedOnCancel(err)
        return
    }

    if g.sem != nil {
        select {
        case <-g.ctx.Done():
            g.markSkippedOnCancel(g.ctx.Err())
            return
        case g.sem <- struct{}{}:
        }
    }

    g.mu.Lock()
    if g.waited {
        g.mu.Unlock()
        g.releaseSem()
        return
    }
    if err := g.ctx.Err(); err != nil {
        g.submitted = true
        g.mu.Unlock()
        g.releaseSem()
        g.fail(err)
        return
    }
    g.submitted = true
    g.wg.Add(1)
    g.mu.Unlock()

    g.spawn(fn)
}

// TryGo 非阻塞尝试提交一个任务；若并发度已满、任务为 nil、组已取消或已进入 Wait()，返回 false。
func (g *Group) TryGo(fn Task) bool {
    if fn == nil {
        return false
    }
    if g.isWaited() {
        return false
    }
    if err := g.ctx.Err(); err != nil {
        g.markSkippedOnCancel(err)
        return false
    }

    if g.sem != nil {
        select {
        case g.sem <- struct{}{}:
        default:
            return false
        }
    }

    g.mu.Lock()
    if g.waited {
        g.mu.Unlock()
        g.releaseSem()
        return false
    }
    if err := g.ctx.Err(); err != nil {
        g.submitted = true
        g.mu.Unlock()
        g.releaseSem()
        g.fail(err)
        return false
    }
    g.submitted = true
    g.wg.Add(1)
    g.mu.Unlock()

    g.spawn(fn)
    return true
}

// Wait 等待任务组完成并返回首个错误（如全部成功或未提交任何任务则返回 nil）。
// 默认等待所有已启动任务安全退出后返回；若开启 WithDetachedFailFast，则在首个错误或 context 取消时立即返回。
// Wait 幂等安全，多次调用返回相同结果。
func (g *Group) Wait() error {
    g.waitOnce.Do(func() {
        g.mu.Lock()
        g.waited = true
        submitted := g.submitted
        g.mu.Unlock()

        if !submitted {
            g.cancel()
            return
        }

        if !g.detachedFailFast {
            g.wg.Wait()
            g.cancel()
            g.waitErr = g.firstErr()
            return
        }

        allDone := make(chan struct{})
        go func() {
            g.wg.Wait()
            close(allDone)
            g.cancel()
        }()

        select {
        case <-g.failedCh:
            g.waitErr = g.firstErr()
        case <-g.parentCtx.Done():
            g.fail(g.parentCtx.Err())
            g.waitErr = g.firstErr()
        case <-allDone:
            g.waitErr = g.firstErr()
        }
    })
    return g.waitErr
}

func (g *Group) spawn(fn Task) {
    go func() {
        defer func() {
            if r := recover(); r != nil {
                g.fail(&PanicError{
                    Value: r,
                    Stack: debug.Stack(),
                })
            }
            g.releaseSem()
            g.wg.Done()
        }()

        if err := fn(g.ctx); err != nil {
            g.fail(err)
        }
    }()
}

func (g *Group) releaseSem() {
    if g.sem != nil {
        <-g.sem
    }
}

func (g *Group) isWaited() bool {
    g.mu.Lock()
    waited := g.waited
    g.mu.Unlock()
    return waited
}

func (g *Group) markSkippedOnCancel(err error) {
    g.mu.Lock()
    if g.waited {
        g.mu.Unlock()
        return
    }
    g.submitted = true
    g.mu.Unlock()
    g.fail(err)
}

func (g *Group) fail(err error) {
    if err == nil {
        return
    }
    g.errMu.Lock()
    if g.err == nil {
        g.err = err
        close(g.failedCh)
        g.cancel()
    }
    g.errMu.Unlock()
}

func (g *Group) firstErr() error {
    g.errMu.Lock()
    err := g.err
    g.errMu.Unlock()
    return err
}
