package lru

import (
    "fmt"
    "sync"
    "sync/atomic"
    "testing"
    "time"
)

func TestLruEvictionOrder(t *testing.T) {
    cache := NewLru(2, 2)
    var loads int

    loader := func(k interface{}) *Element {
        loads++
        return &Element{Key: k, Val: fmt.Sprintf("v-%v-%d", k, loads)}
    }

    e1 := cache.Get("k1", loader)
    e2 := cache.Get("k2", loader)
    if e1.Val != "v-k1-1" || e2.Val != "v-k2-2" {
        t.Fatalf("unexpected initial elements: %+v %+v", e1, e2)
    }

    // Touch k1 so k2 becomes least recently used
    if got := cache.Get("k1", loader); got.Val != "v-k1-1" || loads != 2 {
        t.Fatalf("expected hit for k1, got %+v loads=%d", got, loads)
    }

    // Insert k3 -> should evict k2
    e3 := cache.Get("k3", loader)
    if e3.Val != "v-k3-3" || loads != 3 {
        t.Fatalf("unexpected k3: %+v loads=%d", e3, loads)
    }

    // k1 still cached
    if got := cache.Get("k1", loader); got.Val != "v-k1-1" || loads != 3 {
        t.Fatalf("expected k1 still cached, got %+v loads=%d", got, loads)
    }

    // k2 was evicted -> must reload
    if got := cache.Get("k2", loader); got.Val != "v-k2-4" || loads != 4 {
        t.Fatalf("expected k2 reloaded, got %+v loads=%d", got, loads)
    }
}

func TestLruEvictionWithMismatchedElementKey(t *testing.T) {
    c := NewLru(2, 2).(*lru)
    var loads int
    // Loader intentionally sets Element.Key different from lookup key
    loader := func(k interface{}) *Element {
        loads++
        return &Element{Key: fmt.Sprintf("normalized:%v", k), Val: loads}
    }

    c.Get("k1", loader)
    c.Get("k2", loader)
    c.Get("k3", loader) // evicts k1

    if len(c.m) != 2 {
        t.Fatalf("map len = %d, want 2 (no leaked entry)", len(c.m))
    }
    // k1 must have been evicted from map as well as list
    if got := c.Get("k1", loader); got.Val != 4 || loads != 4 {
        t.Fatalf("expected k1 reloaded after eviction, got %+v loads=%d", got, loads)
    }
}

func TestLruEdgeCases(t *testing.T) {
    // Nil loader or loader returning nil
    c := NewLru(2, 1)
    if got := c.Get("missing", nil); got != nil {
        t.Fatalf("expected nil with nil loader, got %+v", got)
    }
    if got := c.Get("nil-ele", func(interface{}) *Element { return nil }); got != nil {
        t.Fatalf("expected nil when loader returns nil, got %+v", got)
    }

    // Non-positive capacity bypasses caching safely
    cZero := NewLru(0, 2)
    var calls int
    for range 3 {
        got := cZero.Get("k", func(k interface{}) *Element {
            calls++
            return &Element{Key: k, Val: calls}
        })
        if got == nil || got.Val != calls {
            t.Fatalf("unexpected zero-cap element: %+v", got)
        }
    }
    if calls != 3 {
        t.Fatalf("zero-cap should not cache: calls=%d", calls)
    }
    if got := cZero.Get("k", nil); got != nil {
        t.Fatalf("zero-cap nil loader = %+v", got)
    }
}

func TestLruConcurrentGetNoRace(t *testing.T) {
    c := NewLru(32, 2)
    var loads atomic.Int64

    var wg sync.WaitGroup
    for i := range 24 {
        wg.Add(1)
        go func(id int) {
            defer wg.Done()
            for j := range 200 {
                key := (id*17 + j) % 64
                ele := c.Get(key, func(k interface{}) *Element {
                    loads.Add(1)
                    return &Element{Key: k, Val: k}
                })
                if ele == nil || ele.Key != key || ele.Val != key {
                    t.Errorf("Get(%d) = %+v", key, ele)
                    return
                }
            }
        }(i)
    }
    wg.Wait()
    if loads.Load() == 0 {
        t.Fatal("expected loader calls > 0")
    }
}

func TestLruLockFreeLoadReentrantSlowAndConcurrentMiss(t *testing.T) {
    c := NewLru(10, 2).(*lru)

    // 1. Callback re-entering Get for another key must not deadlock
    got := c.Get("outer", func(k interface{}) *Element {
        inner := c.Get("inner", func(ik interface{}) *Element {
            return &Element{Key: ik, Val: "inner-val"}
        })
        return &Element{Key: k, Val: "outer+" + inner.Val.(string)}
    })
    if got == nil || got.Val != "outer+inner-val" {
        t.Fatalf("reentrant Get = %+v", got)
    }

    // 2. Reading cached key during slow load on another key must not block
    c.Get("cached", func(k interface{}) *Element {
        return &Element{Key: k, Val: "fast"}
    })
    slowStarted := make(chan struct{})
    releaseSlow := make(chan struct{})
    slowDone := make(chan struct{})
    go func() {
        defer close(slowDone)
        c.Get("slow", func(k interface{}) *Element {
            close(slowStarted)
            <-releaseSlow
            return &Element{Key: k, Val: "slow-val"}
        })
    }()
    <-slowStarted

    start := time.Now()
    hit := c.Get("cached", nil)
    if hit == nil || hit.Val != "fast" || time.Since(start) > 100*time.Millisecond {
        close(releaseSlow)
        t.Fatalf("cached Get blocked or failed during slow load: %+v (%v)", hit, time.Since(start))
    }
    close(releaseSlow)
    <-slowDone

    // 3. Concurrent miss on same key keeps exactly one list/map entry and returns consistent element
    var wg sync.WaitGroup
    const callers = 12
    results := make([]*Element, callers)
    gate := make(chan struct{})
    for i := range callers {
        wg.Add(1)
        go func(idx int) {
            defer wg.Done()
            <-gate
            results[idx] = c.Get("same-miss", func(k interface{}) *Element {
                time.Sleep(5 * time.Millisecond)
                return &Element{Key: k, Val: idx}
            })
        }(i)
    }
    close(gate)
    wg.Wait()

    c.mu.Lock()
    listLen := c.list.Len()
    mapLen := len(c.m)
    c.mu.Unlock()
    if listLen != mapLen {
        t.Fatalf("list len (%d) != map len (%d) after concurrent same-key miss", listLen, mapLen)
    }
    for i, r := range results {
        if r == nil || r != results[0] {
            t.Fatalf("caller %d got inconsistent element %+v vs %+v", i, r, results[0])
        }
    }
}

func TestLruInvalidKeyPanicDoesNotDeadlock(t *testing.T) {
    c := NewLru(4, 2)

    panicked := false
    func() {
        defer func() {
            if recover() != nil {
                panicked = true
            }
        }()
        // Slice is unhashable and triggers panic on map lookup
        _ = c.Get([]int{1, 2}, func(k interface{}) *Element {
            return &Element{Key: k, Val: "bad"}
        })
    }()
    if !panicked {
        t.Fatal("expected panic for unhashable slice key")
    }

    // Subsequent normal Get/write on same LRU must succeed without deadlocking
    done := make(chan *Element, 1)
    go func() {
        _ = c.Get("ok", func(k interface{}) *Element {
            return &Element{Key: k, Val: "value"}
        })
        done <- c.Get("ok", nil)
    }()

    select {
    case got := <-done:
        if got == nil || got.Val != "value" {
            t.Fatalf("Get after recovered panic = %+v, want value", got)
        }
    case <-time.After(time.Second):
        t.Fatal("LRU deadlocked after panic on unhashable key")
    }
}
