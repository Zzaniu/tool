package str_set

import "testing"

func TestStrSetOperationsAndNilSafety(t *testing.T) {
    s1 := NewFromStrSlice([]string{"1", "2", "4"})
    s2 := NewFromStrSlice([]string{"1", "2", "5"})

    if s1.Same(s2) || !NewStrSet().Same(NewStrSet()) || s1.Same(nil) {
        t.Fatal("Same checks failed")
    }
    if !s1.Union(nil).Same(s1) {
        t.Fatalf("Union(nil) = %v, want %v", s1.Union(nil), s1)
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
}
