package redis_cache

import (
    "context"
    "slices"
    "sync"
    "time"

    "github.com/Zzaniu/tool/cache/v2"
)

type delayedDeleteTask struct {
    keys      []string
    executeAt time.Time
}

type delayedDeleter struct {
    delay   time.Duration
    timeout time.Duration
    exec    func(ctx context.Context, keys []string) error
    onError func(ctx context.Context, err error)

    mu          sync.RWMutex
    closed      bool
    drained     bool
    abortErr    error
    queue       chan delayedDeleteTask
    baseCtx     context.Context
    baseCancel  context.CancelFunc
    workersDone chan struct{}
    wg          sync.WaitGroup
}

func newDelayedDeleter(
    delay time.Duration,
    timeout time.Duration,
    queueSize int,
    workers int,
    exec func(ctx context.Context, keys []string) error,
    onError func(ctx context.Context, err error),
) *delayedDeleter {
    baseCtx, baseCancel := context.WithCancel(context.Background())
    d := &delayedDeleter{
        delay:       delay,
        timeout:     timeout,
        exec:        exec,
        onError:     onError,
        queue:       make(chan delayedDeleteTask, queueSize),
        baseCtx:     baseCtx,
        baseCancel:  baseCancel,
        workersDone: make(chan struct{}),
    }
    for range workers {
        d.wg.Add(1)
        go d.runWorker()
    }
    return d
}

func (d *delayedDeleter) Enqueue(ctx context.Context, keys []string) {
    if len(keys) == 0 {
        return
    }
    task := delayedDeleteTask{
        keys:      slices.Clone(keys),
        executeAt: time.Now().Add(d.delay),
    }

    d.mu.RLock()
    if d.closed {
        d.mu.RUnlock()
        d.reportError(ctx, cache.ErrClosed)
        return
    }
    select {
    case d.queue <- task:
        d.mu.RUnlock()
    default:
        d.mu.RUnlock()
        d.reportError(ctx, cache.ErrDelayedQueueFull)
    }
}

func (d *delayedDeleter) runWorker() {
    defer d.wg.Done()
    for task := range d.queue {
        if wait := time.Until(task.executeAt); wait > 0 {
            timer := time.NewTimer(wait)
            select {
            case <-timer.C:
            case <-d.baseCtx.Done():
                if !timer.Stop() {
                    select {
                    case <-timer.C:
                    default:
                    }
                }
                return
            }
        }

        if d.baseCtx.Err() != nil {
            return
        }

        execCtx, cancel := context.WithTimeout(d.baseCtx, d.timeout)
        err := d.exec(execCtx, task.keys)
        if err != nil {
            d.reportError(context.WithoutCancel(execCtx), err)
        }
        cancel()
    }
}

func (d *delayedDeleter) Close(ctx context.Context) error {
    if ctx == nil {
        return cache.ErrInvalidContext
    }

    d.mu.Lock()
    if !d.closed {
        d.closed = true
        close(d.queue)
        go func() {
            d.wg.Wait()
            d.mu.Lock()
            d.drained = true
            d.mu.Unlock()
            d.baseCancel()
            close(d.workersDone)
        }()
    }
    d.mu.Unlock()

    select {
    case <-d.workersDone:
        d.mu.Lock()
        err := d.abortErr
        d.mu.Unlock()
        return err
    case <-ctx.Done():
        err := ctx.Err()
        d.mu.Lock()
        if d.drained {
            finalErr := d.abortErr
            d.mu.Unlock()
            return finalErr
        }
        if d.abortErr == nil {
            d.abortErr = err
        }
        d.mu.Unlock()
        d.baseCancel()
        return err
    }
}

func (d *delayedDeleter) reportError(ctx context.Context, err error) {
    if d.onError != nil && err != nil {
        d.onError(ctx, err)
    }
}
