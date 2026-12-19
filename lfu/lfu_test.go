package lfu

import (
    "fmt"
    "sync"
    "testing"
)

func TestNewLfu(t *testing.T) {
    for i := 0; i < 200; i++ {
        lfuCache := NewLfu(3)
        lfuCache.Set("key1", "value1")
        lfuCache.Set("key2", "value2")
        lfuCache.Set("key3", "value3")

        if _, ok := lfuCache.Get("key1"); !ok {
            t.Fatalf("key1 should exist")
        }
        if _, ok := lfuCache.Get("key2"); !ok {
            t.Fatalf("key2 should exist")
        }
        lfuCache.Set("key4", "value4")
        if _, ok := lfuCache.Get("key3"); ok {
            t.Fatalf("key3 should have been evicted")
        }
        if _, ok := lfuCache.Get("key1"); !ok {
            t.Fatalf("key1 should exist")
        }
        for range 2 {
            if _, ok := lfuCache.Get("key4"); !ok {
                t.Fatalf("key4 should exist")
            }
        }
        lfuCache.Evict(1)
        if _, ok := lfuCache.Get("key2"); ok {
            t.Fatalf("key2 should have been evicted")
        }
    }
}

func TestLfuUpdateExistingKeyWhenFullDoesNotEvict(t *testing.T) {
    c := NewLfu(2)
    c.Set("a", 1)
    c.Set("b", 2)

    // Updating existing key "a" when at capacity must NOT evict "b" (or "a")
    c.Set("a", 10)
    if c.Size() != 2 {
        t.Fatalf("Size() = %d, want 2", c.Size())
    }
    if v, ok := c.Get("a"); !ok || v != 10 {
        t.Fatalf("Get(a) = %v, %v; want 10, true", v, ok)
    }
    if v, ok := c.Get("b"); !ok || v != 2 {
        t.Fatalf("Get(b) = %v, %v; want 2, true", v, ok)
    }
}

func TestLfuConcurrentNoRaceAndCapacityBound(t *testing.T) {
    const capLimit = 16
    c := NewLfu(capLimit)

    var wg sync.WaitGroup
    for i := range 16 {
        wg.Add(1)
        go func(id int) {
            defer wg.Done()
            for j := range 200 {
                k := fmt.Sprintf("k-%d", (id*7+j)%32)
                c.Set(k, j)
                c.Get(k)
                if sz := c.Size(); sz > capLimit {
                    t.Errorf("Size() = %d exceeded cap %d", sz, capLimit)
                    return
                }
                if j%50 == 0 {
                    c.Evict(1)
                }
            }
        }(i)
    }
    wg.Wait()
    if sz := c.Size(); sz > capLimit {
        t.Fatalf("final Size() = %d exceeded cap %d", sz, capLimit)
    }
}
