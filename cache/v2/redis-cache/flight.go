package redis_cache

import (
    "context"
    "errors"
    "fmt"
    "runtime/debug"
    "sync"
    "time"
)

type flightCall struct {
    done       chan struct{}
    exited     chan struct{}
    finishOnce sync.Once
    stopAfter  func() bool
    cancel     context.CancelFunc
    waiters    int
    val        string
    err        error
}

// flightGroup 合并同 key 的并发回源调用，并按等待方引用计数与单一 flightTimeout 控制取消：
// 单个等待方取消不会中断其他等待方；全部等待方取消时立即取消在途回源；
// 完成与超时通过 finishOnce 共用一次结果提交，确保同轮未主动取消的等待方看到完全一致的最终结果。
type flightGroup struct {
    mu    sync.Mutex
    calls map[string]*flightCall
}

func (g *flightGroup) Do(ctx context.Context, key string, timeout time.Duration, fn func(context.Context) (string, error)) (string, error) {
    if err := ctx.Err(); err != nil {
        return "", err
    }

    g.mu.Lock()
    if g.calls == nil {
        g.calls = make(map[string]*flightCall)
    }
    if c, ok := g.calls[key]; ok {
        c.waiters++
        g.mu.Unlock()
        return g.wait(ctx, key, c)
    }

    baseCtx := context.WithoutCancel(ctx)
    var (
        flightCtx context.Context
        cancel    context.CancelFunc
    )
    c := &flightCall{
        done:    make(chan struct{}),
        exited:  make(chan struct{}),
        waiters: 1,
    }
    if timeout > 0 {
        flightCtx, cancel = context.WithTimeout(baseCtx, timeout)
        c.cancel = cancel
        c.stopAfter = context.AfterFunc(flightCtx, func() {
            if errors.Is(flightCtx.Err(), context.DeadlineExceeded) {
                g.finish(key, c, "", context.DeadlineExceeded)
            }
        })
    } else {
        flightCtx, cancel = context.WithCancel(baseCtx)
        c.cancel = cancel
    }

    g.calls[key] = c
    g.mu.Unlock()

    go func() {
        var (
            val string
            err error
        )
        defer func() {
            if r := recover(); r != nil {
                val = ""
                err = fmt.Errorf("redis cache loader panic: %v\n%s", r, debug.Stack())
            }
            if c.stopAfter != nil {
                c.stopAfter()
            }
            g.finish(key, c, val, err)
            cancel()
            close(c.exited)
        }()
        val, err = fn(flightCtx)
    }()

    return g.wait(ctx, key, c)
}

func (g *flightGroup) finish(key string, c *flightCall, val string, err error) {
    c.finishOnce.Do(func() {
        c.val = val
        c.err = err
        g.evict(key, c)
        close(c.done)
    })
}

func (g *flightGroup) wait(ctx context.Context, key string, c *flightCall) (string, error) {
    select {
    case <-c.done:
        return c.val, c.err
    case <-ctx.Done():
        g.leave(key, c)
        return "", ctx.Err()
    }
}

func (g *flightGroup) evict(key string, c *flightCall) {
    g.mu.Lock()
    if g.calls[key] == c {
        delete(g.calls, key)
    }
    g.mu.Unlock()
}

func (g *flightGroup) leave(key string, c *flightCall) {
    g.mu.Lock()
    c.waiters--
    if c.waiters == 0 {
        if g.calls[key] == c {
            delete(g.calls, key)
        }
        if c.stopAfter != nil {
            c.stopAfter()
        }
        c.cancel()
    }
    g.mu.Unlock()
}
