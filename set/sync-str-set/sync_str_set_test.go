package sync_str_set

import (
    "sync"
    "testing"
)

func TestSyncStrSetOperationsAndNoDeadlock(t *testing.T) {
    s1 := NewFromStrSlice([]string{"1", "2", "4"})
    s2 := NewFromStrSlice([]string{"1", "2", "5"})

    if s1.Same(s2) || !s1.Same(s1) || !NewSyncStrSet().Same(NewSyncStrSet()) {
        t.Fatal("Same checks failed")
    }
    if s1.Same(nil) {
        t.Fatal("Same(nil) should be false")
    }
    if !s1.Union(nil).Same(s1) || !s1.Difference(nil).Same(s1) || !s1.Intersect(nil).IsEmpty() {
        t.Fatal("nil operand checks failed")
    }
    if !s1.Difference(s2).Same(NewFromStrSlice([]string{"4"})) {
        t.Fatalf("Difference = %v", s1.Difference(s2))
    }
    if !s1.Intersect(s2).Same(NewFromStrSlice([]string{"1", "2"})) {
        t.Fatalf("Intersect = %v", s1.Intersect(s2))
    }
    if !s1.Union(s2).Same(NewFromStrSlice([]string{"1", "2", "4", "5"})) {
        t.Fatalf("Union = %v", s1.Union(s2))
    }

    var wg sync.WaitGroup
    for i := range 6 {
        wg.Add(1)
        go func(id int) {
            defer wg.Done()
            for j := 0; j < 100; j++ {
                if id%2 == 0 {
                    _ = s1.Same(s2)
                    _ = s1.Union(s1)
                    s1.Add("x")
                } else {
                    _ = s2.Same(s1)
                    _ = s2.Intersect(s1)
                    s2.Remove("x")
                }
            }
        }(i)
    }
    wg.Wait()
}
