package safe_goroutine

import (
    "context"
    "errors"
    "runtime"
    "strings"
    "sync"
    "sync/atomic"
    "testing"
    "time"
)

func TestGroupSuccessEmptyAndRun(t *testing.T) {
    // 0 tasks -> nil
    gEmpty := New(context.Background())
    if err := gEmpty.Wait(); err != nil {
        t.Fatalf("empty Wait() = %v, want nil", err)
    }
    // Idempotent Wait
    if err := gEmpty.Wait(); err != nil {
        t.Fatalf("second empty Wait() = %v, want nil", err)
    }

    // Normal Run convenience helper
    var count atomic.Int32
    tasks := make([]Task, 25)
    for i := range tasks {
        tasks[i] = func(context.Context) error {
            count.Add(1)
            return nil
        }
    }
    if err := Run(context.Background(), tasks, WithLimit(5)); err != nil {
        t.Fatalf("Run failed: %v", err)
    }
    if got := count.Load(); got != 25 {
        t.Fatalf("executed tasks = %d, want 25", got)
    }
}

func TestGroupConcurrencyLimits(t *testing.T) {
    checkLimit := func(name string, opts []Option, total int, maxExpected int32) {
        t.Helper()
        g := New(context.Background(), opts...)
        var active atomic.Int32
        var peak atomic.Int32

        for range total {
            g.Go(func(context.Context) error {
                cur := active.Add(1)
                for {
                    prev := peak.Load()
                    if cur <= prev || peak.CompareAndSwap(prev, cur) {
                        break
                    }
                }
                time.Sleep(5 * time.Millisecond)
                active.Add(-1)
                return nil
            })
        }
        if err := g.Wait(); err != nil {
            t.Fatalf("%s: Wait() = %v", name, err)
        }
        if maxExpected > 0 && peak.Load() > maxExpected {
            t.Fatalf("%s: peak concurrency = %d, want <= %d", name, peak.Load(), maxExpected)
        }
    }

    // Default limit is 10
    checkLimit("default limit 10", nil, 30, 10)
    // Custom small limit
    checkLimit("custom limit 3", []Option{WithLimit(3)}, 15, 3)
    // Limit above old 500 cap is not truncated
    gHigh := New(context.Background(), WithLimit(800))
    if cap(gHigh.sem) != 800 {
        t.Fatalf("WithLimit(800) sem cap = %d, want 800", cap(gHigh.sem))
    }
    _ = gHigh.Wait()

    // Unlimited
    gUnlim := New(context.Background(), WithUnlimited())
    if gUnlim.sem != nil {
        t.Fatal("WithUnlimited should have nil sem")
    }
    checkLimit("unlimited", []Option{WithUnlimited()}, 40, 0)

    // WithLimit(0) also means unlimited
    gZero := New(context.Background(), WithLimit(0))
    if gZero.sem != nil {
        t.Fatal("WithLimit(0) should have nil sem")
    }
    _ = gZero.Wait()
}

func TestGroupTryGo(t *testing.T) {
    g := New(context.Background(), WithLimit(1))
    started := make(chan struct{})
    release := make(chan struct{})

    if !g.TryGo(func(context.Context) error {
        close(started)
        <-release
        return nil
    }) {
        t.Fatal("first TryGo should succeed")
    }
    <-started

    if g.TryGo(func(context.Context) error { return nil }) {
        t.Fatal("second TryGo should fail while limit=1 is saturated")
    }
    if g.TryGo(nil) {
        t.Fatal("TryGo(nil) should return false")
    }

    close(release)
    if err := g.Wait(); err != nil {
        t.Fatalf("Wait() = %v", err)
    }

    if g.TryGo(func(context.Context) error { return nil }) {
        t.Fatal("TryGo after Wait should return false")
    }
}

func TestGroupFailFastCancelsPeersAndSkipsQueuedTasks(t *testing.T) {
    wantErr := errors.New("db failure")
    g := New(context.Background(), WithLimit(2))

    peerCanceled := make(chan struct{})
    task1Started := make(chan struct{})

    // Task 1 blocks on group ctx
    g.Go(func(ctx context.Context) error {
        close(task1Started)
        <-ctx.Done()
        close(peerCanceled)
        return ctx.Err()
    })
    <-task1Started

    // Task 2 fails immediately -> triggers cancel
    g.Go(func(context.Context) error {
        return wantErr
    })

    // Wait for cancel to propagate before submitting task 3
    select {
    case <-peerCanceled:
    case <-time.After(time.Second):
        t.Fatal("peer task was not canceled on fail-fast error")
    }

    var skippedRan atomic.Bool
    g.Go(func(context.Context) error {
        skippedRan.Store(true)
        return nil
    })

    err := g.Wait()
    if !errors.Is(err, wantErr) {
        t.Fatalf("Wait() = %v, want %v", err, wantErr)
    }
    if skippedRan.Load() {
        t.Fatal("task submitted after cancellation must not execute")
    }
}

func TestGroupPanicRecovery(t *testing.T) {
    // 1. String panic
    g1 := New(context.Background())
    peerCanceled := make(chan struct{})
    g1.Go(func(ctx context.Context) error {
        <-ctx.Done()
        close(peerCanceled)
        return ctx.Err()
    })
    g1.Go(func(context.Context) error {
        panic("unexpected nil deref")
    })

    err := g1.Wait()
    var panicErr *PanicError
    if !errors.As(err, &panicErr) {
        t.Fatalf("expected *PanicError, got %T: %v", err, err)
    }
    if panicErr.Value != "unexpected nil deref" || len(panicErr.Stack) == 0 {
        t.Fatalf("unexpected PanicError fields: value=%v stackLen=%d", panicErr.Value, len(panicErr.Stack))
    }
    if !strings.Contains(panicErr.Error(), "unexpected nil deref") || !strings.Contains(panicErr.Error(), "goroutine") {
        t.Fatalf("PanicError.Error() missing details: %s", panicErr.Error())
    }
    select {
    case <-peerCanceled:
    default:
        t.Fatal("peer should have been canceled before Wait returned")
    }

    // 2. Error panic supports Unwrap / errors.Is
    sentinel := errors.New("boom error")
    err2 := Run(context.Background(), []Task{
        func(context.Context) error {
            panic(sentinel)
        },
    })
    if !errors.Is(err2, sentinel) {
        t.Fatalf("errors.Is(panicErr, sentinel) = false, got %v", err2)
    }
}

func TestGroupDefaultWaitVsDetachedFailFast(t *testing.T) {
    wantErr := errors.New("fast fail")

    // 1. Default errgroup mode waits for already-started slow task to finish
    var slowFinished atomic.Bool
    gDefault := New(context.Background())
    gDefault.Go(func(context.Context) error {
        time.Sleep(60 * time.Millisecond)
        slowFinished.Store(true)
        return nil
    })
    gDefault.Go(func(context.Context) error {
        return wantErr
    })
    if err := gDefault.Wait(); !errors.Is(err, wantErr) {
        t.Fatalf("default Wait() = %v, want %v", err, wantErr)
    }
    if !slowFinished.Load() {
        t.Fatal("default mode must wait for started tasks to finish before Wait returns")
    }

    // 2. Detached fail-fast returns immediately without waiting for uncancelable slow task
    runtime.GC()
    time.Sleep(15 * time.Millisecond)
    beforeGoroutines := runtime.NumGoroutine()

    releaseSlow := make(chan struct{})
    slowExited := make(chan struct{})
    gDetached := New(context.Background(), WithDetachedFailFast())
    gDetached.Go(func(context.Context) error {
        <-releaseSlow
        close(slowExited)
        return nil
    })
    gDetached.Go(func(context.Context) error {
        return wantErr
    })

    start := time.Now()
    err := gDetached.Wait()
    elapsed := time.Since(start)
    if !errors.Is(err, wantErr) {
        t.Fatalf("detached Wait() = %v, want %v", err, wantErr)
    }
    if elapsed > 200*time.Millisecond {
        t.Fatalf("detached Wait() took %v, expected immediate return", elapsed)
    }
    // Idempotent second Wait
    if err2 := gDetached.Wait(); !errors.Is(err2, wantErr) {
        t.Fatalf("second detached Wait() = %v, want %v", err2, wantErr)
    }

    // Release slow task and ensure clean exit with no goroutine leak
    close(releaseSlow)
    select {
    case <-slowExited:
    case <-time.After(time.Second):
        t.Fatal("detached slow task did not exit after release")
    }
    time.Sleep(30 * time.Millisecond)
    runtime.GC()
    if after := runtime.NumGoroutine(); after > beforeGoroutines+5 {
        t.Fatalf("possible goroutine leak in detached mode: before=%d after=%d", beforeGoroutines, after)
    }
}

func TestGroupDetachedFailFastAllSuccess(t *testing.T) {
    for i := range 500 {
        g := New(context.Background(), WithDetachedFailFast())
        g.Go(func(context.Context) error {
            return nil
        })
        if err := g.Wait(); err != nil {
            t.Fatalf("iter %d: detached all-success Wait() = %v, want nil", i, err)
        }
    }
}

func TestGroupDetachedFailFastParentTimeout(t *testing.T) {
    ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
    defer cancel()

    releaseSlow := make(chan struct{})
    defer close(releaseSlow)

    g := New(ctx, WithDetachedFailFast())
    g.Go(func(context.Context) error {
        <-releaseSlow
        return nil
    })

    start := time.Now()
    err := g.Wait()
    if !errors.Is(err, context.DeadlineExceeded) {
        t.Fatalf("Wait() = %v, want DeadlineExceeded", err)
    }
    if time.Since(start) > 300*time.Millisecond {
        t.Fatalf("detached parent timeout Wait() blocked too long")
    }
}

func TestGroupNilSafetyCanceledCtxAndConcurrentGoWait(t *testing.T) {
    // Nil context and nil task
    gNil := New(nil, nil)
    gNil.Go(nil)
    if err := gNil.Wait(); err != nil {
        t.Fatalf("nil ctx / nil task Wait() = %v, want nil", err)
    }

    // Pre-canceled context with submitted task must return context.Canceled
    for range 50 {
        ctx, cancel := context.WithCancel(context.Background())
        cancel()
        g := New(ctx)
        ran := false
        g.Go(func(context.Context) error {
            ran = true
            return nil
        })
        if err := g.Wait(); !errors.Is(err, context.Canceled) {
            t.Fatalf("pre-canceled Wait() = %v, want context.Canceled", err)
        }
        if ran {
            t.Fatal("task should not run on pre-canceled context")
        }
    }

    // Concurrent Go + Wait must never panic or race
    for range 20 {
        g := New(context.Background(), WithLimit(4))
        var wg sync.WaitGroup
        for range 8 {
            wg.Add(1)
            go func() {
                defer wg.Done()
                for range 10 {
                    g.Go(func(context.Context) error {
                        time.Sleep(time.Millisecond)
                        return nil
                    })
                }
            }()
        }
        time.Sleep(2 * time.Millisecond)
        _ = g.Wait()
        wg.Wait()
    }
}
