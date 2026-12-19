package lru

import (
    "fmt"
    "sync"
    "sync/atomic"
    "testing"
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
