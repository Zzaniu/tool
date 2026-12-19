package set

import (
    "testing"
)

func TestSetOperationsAndEdgeCases(t *testing.T) {
    s1 := NewFromSlice([]string{"1", "2", "4"})
    s2 := NewFromSlice([]string{"1", "2", "5"})

    if s1.Same(s2) {
        t.Fatal("s1 and s2 should not be same")
    }
    if !s1.Same(s1) {
        t.Fatal("s1.Same(s1) should be true")
    }
    if !NewSet[string]().Same(NewSet[string]()) {
        t.Fatal("empty sets should be same")
    }
    if s1.Same(nil) {
        t.Fatal("Same(nil) should be false")
    }

    if !s1.Difference(s2).Same(NewFromSlice([]string{"4"})) {
        t.Fatalf("unexpected diff s1-s2: %v", s1.Difference(s2))
    }
    if !s1.Intersect(s2).Same(NewFromSlice([]string{"1", "2"})) {
        t.Fatalf("unexpected intersect: %v", s1.Intersect(s2))
    }
    if !s1.Union(s2).Same(NewFromSlice([]string{"1", "2", "4", "5"})) {
        t.Fatalf("unexpected union: %v", s1.Union(s2))
    }
    if !s1.Union(nil).Same(s1) {
        t.Fatalf("Union(nil) = %v, want %v", s1.Union(nil), s1)
    }

    // Zero-value Set must not panic on Add
    var zero Set[int]
    if !zero.Add(42) || !zero.Contains(42) || zero.Len() != 1 {
        t.Fatalf("zero-value Set failed: %+v", zero)
    }
    if !(&Set[int]{}).Same(&Set[int]{}) {
        t.Fatal("two zero-value empty sets should be same")
    }

    // TSet zero-value & operations
    var tZero TSet[string]
    if !tZero.Add("a") || !tZero.Contains("a") {
        t.Fatalf("zero-value TSet failed")
    }
    ts1 := TNewFromSlice([]string{"1", "2"})
    ts2 := TNewFromSlice([]string{"2", "3"})
    if !ts1.Intersect(ts2).Same(TNewFromSlice([]string{"2"})) {
        t.Fatalf("TSet Intersect = %v", ts1.Intersect(ts2))
    }
    if !TNewSet[string]().Same(TNewSet[string]()) {
        t.Fatal("empty TSets should be same")
    }
}
