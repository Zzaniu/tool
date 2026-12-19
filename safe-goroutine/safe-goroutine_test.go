package safe_goroutine

import (
    "context"
    "errors"
    "fmt"
    "runtime"
    "strings"
    "sync/atomic"
    "testing"
    "time"
)

func TestSafeGoroutine(t *testing.T) {
    ctx, cancelFunc := context.WithTimeout(context.Background(), time.Second*2)
    defer cancelFunc()
    wantErr := errors.New("task3 error")
    s := NewSafeGoroutine(ctx)
    s.Add(func() error {
        time.Sleep(50 * time.Millisecond)
        return nil
    }, func() error {
        time.Sleep(80 * time.Millisecond)
        return nil
    }, func() error {
        return wantErr
    })
    s.Do()
    if err := s.Wait(); !errors.Is(err, wantErr) {
        t.Fatalf("Wait() = %v, want %v", err, wantErr)
    }
}

func TestSafeGoroutineEmptyAdd(t *testing.T) {
    s := NewSafeGoroutine(context.Background())
    s.Add()
    s.Do()
    if err := s.Wait(); err != nil {
        t.Fatalf("Wait() on empty add = %v, want nil", err)
    }
}

func TestSafeGoroutineRepeatedError(t *testing.T) {
    wantErr := errors.New("task3 error")
    for i := 0; i < 100; i++ {
        s := NewSafeGoroutineWithTaskNum(context.Background(), 2)
        s.Add(func() error {
            time.Sleep(time.Millisecond)
            return nil
        }, func() error {
            time.Sleep(time.Millisecond)
            return nil
        }, func() error {
            return wantErr
        })
        if err := s.DoAndWait(); err == nil {
            t.Fatalf("iter %d: expected error, got nil", i)
        }
    }
}

func TestSafeGoroutineCanceledContextNeverReturnsNil(t *testing.T) {
    for i := 0; i < 100; i++ {
        ctx, cancel := context.WithCancel(context.Background())
        cancel()
        s := NewSafeGoroutine(ctx)
        s.Add(func() error { return nil })
        if err := s.DoAndWait(); !errors.Is(err, context.Canceled) {
            t.Fatalf("iter %d: Wait() = %v, want context.Canceled", i, err)
        }
    }
}

func TestSafeGoroutinePanicRecoveryAndNilSafety(t *testing.T) {
    // Nil context and nil task should not crash
    sNil := NewSafeGoroutine(nil)
    sNil.Add(nil, func() error { return nil })
    if err := sNil.DoAndWait(); err != nil {
        t.Fatalf("nil ctx / nil task = %v, want nil", err)
    }

    // Panic in task is recovered with stack trace
    sPanic := NewSafeGoroutine(context.Background())
    sPanic.Add(func() error {
        panic("legacy boom")
    })
    err := sPanic.DoAndWait()
    if err == nil || !strings.Contains(err.Error(), "legacy boom") || !strings.Contains(err.Error(), "goroutine") {
        t.Fatalf("expected panic error with stack, got %v", err)
    }
}

func TestSafeGoroutineNoGoroutineLeakOnCancel(t *testing.T) {
    runtime.GC()
    time.Sleep(20 * time.Millisecond)
    before := runtime.NumGoroutine()

    boom := errors.New("boom")
    for i := 0; i < 20; i++ {
        s := NewSafeGoroutine(context.Background())
        s.Add(
            func() error {
                time.Sleep(15 * time.Millisecond)
                return nil
            },
            func() error {
                time.Sleep(15 * time.Millisecond)
                return nil
            },
            func() error {
                return boom
            },
        )
        if err := s.DoAndWait(); !errors.Is(err, boom) {
            t.Fatalf("iter %d: err = %v, want %v", i, err, boom)
        }
    }

    // Wait for slow uncancelable tasks to finish their 15ms sleep and exit cleanly
    time.Sleep(100 * time.Millisecond)
    runtime.GC()
    after := runtime.NumGoroutine()
    if after > before+5 {
        t.Fatalf("possible goroutine leak: before=%d after=%d", before, after)
    }
}

func TestSafeGoroutineHighThroughputStress(t *testing.T) {
    for i := 0; i < 50; i++ {
        sg := NewSafeGoroutineWithTaskNum(context.Background(), 10)
        tasks := make([]func() error, 100)
        for j := range tasks {
            tasks[j] = func() error { return nil }
        }
        sg.Add(tasks...)
        if err := sg.DoAndWait(); err != nil {
            t.Fatalf("iter %d: unexpected error %v", i, err)
        }
    }
}

func TestSafeGoroutineMisusePanicsPreserved(t *testing.T) {
    assertPanics := func(name string, fn func()) {
        t.Helper()
        defer func() {
            if recover() == nil {
                t.Fatalf("%s: expected panic, got none", name)
            }
        }()
        fn()
    }

    assertPanics("Do without Add", func() {
        s := NewSafeGoroutine(context.Background())
        s.Do()
    })
    assertPanics("Wait without Do", func() {
        s := NewSafeGoroutine(context.Background())
        _ = s.Wait()
    })
    assertPanics("Double Do", func() {
        s := NewSafeGoroutine(context.Background())
        s.Add(func() error { return nil })
        s.Do()
        defer func() { _ = s.Wait() }()
        s.Do()
    })
    assertPanics("Double Wait", func() {
        s := NewSafeGoroutine(context.Background())
        s.Add(func() error { return nil })
        _ = s.DoAndWait()
        _ = s.Wait()
    })
    assertPanics("Add after Do", func() {
        s := NewSafeGoroutine(context.Background())
        s.Add(func() error { return nil })
        s.Do()
        defer func() { _ = s.Wait() }()
        s.Add(func() error { return fmt.Errorf("late") })
    })
}

func TestSafeGoroutineConcurrentDoAndWaitBothPaths(t *testing.T) {
    for _, tc := range []struct {
        name      string
        limit     int
        taskCount int
    }{
        {name: "direct-do", limit: 10, taskCount: 5},
        {name: "pool-do2", limit: 3, taskCount: 12},
    } {
        t.Run(tc.name, func(t *testing.T) {
            for iter := range 30 {
                s := NewSafeGoroutineWithTaskNum(context.Background(), tc.limit)
                var ran atomic.Int32
                for range tc.taskCount {
                    s.Add(func() error {
                        time.Sleep(time.Millisecond)
                        ran.Add(1)
                        return nil
                    })
                }
                waitErrCh := make(chan error, 1)
                go func() {
                    for {
                        // Retry until Do publishes isRan, simulating concurrent Wait racing with Do
                        var waitErr error
                        panicked := false
                        func() {
                            defer func() {
                                if r := recover(); r != nil {
                                    panicked = true
                                }
                            }()
                            waitErr = s.Wait()
                        }()
                        if !panicked {
                            waitErrCh <- waitErr
                            return
                        }
                        runtime.Gosched()
                    }
                }()
                s.Do()
                if err := <-waitErrCh; err != nil {
                    t.Fatalf("iter %d: Wait() = %v, want nil", iter, err)
                }
                if got := int(ran.Load()); got != tc.taskCount {
                    t.Fatalf("iter %d: ran = %d, want %d (Wait returned early)", iter, got, tc.taskCount)
                }
            }
        })
    }
}
