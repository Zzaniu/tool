package redis_cache

import (
    "context"
    "fmt"
    "runtime/debug"
    "sync"
    "time"
)

type flightCall struct {
    done       chan struct{}
    cancel     context.CancelFunc
    waiters    int
    val        string
    err        error
    panicked   bool
    panicVal   any
    panicStack []byte
}

// flightGroup 合并同 key 的并发回源调用，并按等待方引用计数控制取消：
// 单个等待方取消不会中断其他等待方，仅当全部等待方均取消或达到 flightTimeout 上限时才取消在途回源。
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
    if timeout > 0 {
        flightCtx, cancel = context.WithTimeout(baseCtx, timeout)
    } else {
        flightCtx, cancel = context.WithCancel(baseCtx)
    }

    c := &flightCall{
        done:    make(chan struct{}),
        cancel:  cancel,
        waiters: 1,
    }
    g.calls[key] = c
    g.mu.Unlock()

    go func() {
        defer func() {
            if r := recover(); r != nil {
                c.panicked = true
                c.panicVal = r
                c.panicStack = debug.Stack()
            }
            cancel()
            g.mu.Lock()
            if g.calls[key] == c {
                delete(g.calls, key)
            }
            g.mu.Unlock()
            close(c.done)
        }()
        c.val, c.err = fn(flightCtx)
    }()

    return g.wait(ctx, key, c)
}

func (g *flightGroup) wait(ctx context.Context, key string, c *flightCall) (string, error) {
    select {
    case <-c.done:
        if c.panicked {
            return "", fmt.Errorf("redis cache loader panic: %v\n%s", c.panicVal, c.panicStack)
        }
        return c.val, c.err
    case <-ctx.Done():
        g.mu.Lock()
        c.waiters--
        if c.waiters == 0 {
            if g.calls[key] == c {
                delete(g.calls, key)
            }
            c.cancel()
        }
        g.mu.Unlock()
        return "", ctx.Err()
    }
}
