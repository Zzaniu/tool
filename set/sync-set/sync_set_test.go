package sync_set

import (
    "errors"
    "sync"
    "testing"
)

func TestSyncSetOperationsAndEdgeCases(t *testing.T) {
    s1 := NewFromSlice([]string{"1", "2", "4"})
    s2 := NewFromSlice([]string{"1", "2", "5"})

    if s1.Same(s2) {
        t.Fatal("s1 and s2 should not be same")
    }
    if !s1.Same(s1) {
        t.Fatal("s1.Same(s1) should be true")
    }
    if !NewSyncSet[string]().Same(NewSyncSet[string]()) {
        t.Fatal("two empty SyncSets must be same")
    }
    if s1.Same(nil) {
        t.Fatal("Same(nil) should be false")
    }

    var nilSet *SyncSet[string]
    if nilSet.Same(s1) || nilSet.Same(nil) {
        t.Fatal("nil SyncSet.Same should be false")
    }
    if !nilSet.Intersect(s1).IsEmpty() || !s1.Intersect(nil).IsEmpty() {
        t.Fatal("Intersect with nil should be empty")
    }
    if !s1.Difference(nil).Same(s1) || !s1.Difference(s1).IsEmpty() {
        t.Fatal("Difference edge cases failed")
    }
    if !s1.Union(nil).Same(s1) || !nilSet.Union(s1).Same(s1) {
        t.Fatal("Union with nil failed")
    }

    if !s1.Difference(s2).Same(NewFromSlice([]string{"4"})) {
        t.Fatalf("unexpected diff: %v", s1.Difference(s2))
    }
    if !s1.Intersect(s2).Same(NewFromSlice([]string{"1", "2"})) {
        t.Fatalf("unexpected intersect: %v", s1.Intersect(s2))
    }
    if !s1.Union(s2).Same(NewFromSlice([]string{"1", "2", "4", "5"})) {
        t.Fatalf("unexpected union: %v", s1.Union(s2))
    }

    // Zero-value SyncSet Add must not panic
    var zero SyncSet[int]
    if !zero.Add(7) || !zero.Contains(7) {
        t.Fatal("zero-value SyncSet.Add failed")
    }
}

func TestSyncSetIterAllowsMutationAndEarlyStop(t *testing.T) {
    s := NewFromSlice([]int{1, 2, 3, 4})
    // Removing elements inside Iter callback must not deadlock
    if err := s.Iter(func(k int) error {
        if k%2 == 0 {
            s.Remove(k)
        }
        return nil
    }); err != nil {
        t.Fatalf("Iter remove failed: %v", err)
    }
    if !s.Same(NewFromSlice([]int{1, 3})) {
        t.Fatalf("after Iter remove got %v, want {1 3}", s)
    }

    // Returning error stops iteration early
    stopErr := errors.New("stop")
    visited := 0
    err := s.Iter(func(k int) error {
        visited++
        return stopErr
    })
    if !errors.Is(err, stopErr) || visited != 1 {
        t.Fatalf("Iter early stop: err=%v visited=%d, want stopErr and 1", err, visited)
    }
}

func TestSyncSetConcurrentNoDeadlockOrRace(t *testing.T) {
    s1 := NewFromSlice([]int{1, 2, 3})
    s2 := NewFromSlice([]int{2, 3, 4})

    var wg sync.WaitGroup
    for i := range 8 {
        wg.Add(1)
        go func(id int) {
            defer wg.Done()
            for j := range 200 {
                switch id % 4 {
                case 0:
                    _ = s1.Same(s2)
                    _ = s1.Intersect(s2)
                    _ = s1.Same(s1)
                    _ = s1.Union(s1)
                case 1:
                    _ = s2.Same(s1)
                    _ = s2.Union(s1)
                    _ = s2.Difference(s1)
                case 2:
                    s1.Add(j % 10)
                    s1.Remove((j + 3) % 10)
                case 3:
                    s2.Add(j % 10)
                    s2.Remove((j + 5) % 10)
                }
            }
        }(i)
    }
    wg.Wait()
}
