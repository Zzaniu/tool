package sync_str_set

import (
    "bytes"
    "fmt"
    "github.com/Zzaniu/tool/set"
    "sync"
    "unsafe"
)

// syncStrSet 保证并发安全
// Deprecated: 将丢弃, 请使用 sync_set.SyncSet
type syncStrSet struct {
    sync.RWMutex
    m map[string]struct{}
}

func lockTwoStrRead(a, b *syncStrSet) func() {
    if a == nil && b == nil {
        return func() {}
    }
    if a == nil {
        b.RLock()
        return b.RUnlock
    }
    if b == nil || a == b {
        a.RLock()
        return a.RUnlock
    }
    if uintptr(unsafe.Pointer(a)) < uintptr(unsafe.Pointer(b)) {
        a.RLock()
        b.RLock()
        return func() {
            b.RUnlock()
            a.RUnlock()
        }
    }
    b.RLock()
    a.RLock()
    return func() {
        a.RUnlock()
        b.RUnlock()
    }
}

func (s *syncStrSet) Contains(key string) bool {
    if s == nil {
        return false
    }
    s.RLock()
    defer s.RUnlock()
    return s.contains(key)
}

func (s *syncStrSet) contains(key string) bool {
    if s == nil {
        return false
    }
    _, exists := s.m[key]
    return exists
}

func (s *syncStrSet) Add(key string) bool {
    if s == nil {
        return false
    }
    if s.Contains(key) {
        return false
    }
    s.Lock()
    defer s.Unlock()
    if s.m == nil {
        s.m = make(map[string]struct{})
    }
    if _, exists := s.m[key]; exists {
        return false
    }
    s.m[key] = struct{}{}
    return true
}

func (s *syncStrSet) Remove(key string) {
    if s == nil {
        return
    }
    if !s.Contains(key) {
        return
    }
    s.Lock()
    defer s.Unlock()
    delete(s.m, key)
}

func (s *syncStrSet) Len() int {
    if s == nil {
        return 0
    }
    s.RLock()
    defer s.RUnlock()
    return len(s.m)
}

func (s *syncStrSet) IsEmpty() bool {
    if s == nil {
        return true
    }
    s.RLock()
    defer s.RUnlock()
    return s.isEmpty()
}

func (s *syncStrSet) isEmpty() bool {
    if s == nil {
        return true
    }
    return len(s.m) == 0
}

func (s *syncStrSet) Clear() {
    if s == nil {
        return
    }
    s.Lock()
    defer s.Unlock()
    if s.isEmpty() {
        return
    }
    s.m = make(map[string]struct{})
}

func (s *syncStrSet) Elements() []string {
    if s == nil {
        return []string{}
    }
    s.RLock()
    defer s.RUnlock()
    if s.isEmpty() {
        return []string{}
    }
    snapshot := make([]string, 0, len(s.m))
    for key := range s.m {
        snapshot = append(snapshot, key)
    }
    return snapshot
}

func (s *syncStrSet) String() string {
    if s == nil {
        return "nil"
    }
    s.RLock()
    defer s.RUnlock()
    var buf bytes.Buffer
    buf.WriteString("SyncStrSet{")
    flag := true
    for k := range s.m {
        if flag {
            flag = false
        } else {
            buf.WriteString(" ")
        }
        buf.WriteString(fmt.Sprintf("%v", k))
    }
    buf.WriteString("}")
    return buf.String()
}

func (s *syncStrSet) rawContainer() map[string]struct{} {
    return s.m
}

// Same 是否相同, 指所包含的元素是否都一致（两个空集视为相同）。
func (s *syncStrSet) Same(other set.Set) bool {
    if s == nil || other == nil {
        return false
    }
    otherSet, ok := other.(*syncStrSet)
    if !ok {
        panic("should be *syncStrSet")
    }
    if otherSet == nil {
        return false
    }
    if s == otherSet {
        return true
    }
    unlock := lockTwoStrRead(s, otherSet)
    defer unlock()

    if len(s.m) != len(otherSet.m) {
        return false
    }
    for key := range s.m {
        if _, exists := otherSet.m[key]; !exists {
            return false
        }
    }
    return true
}

// Intersect 交集.
func (s *syncStrSet) Intersect(other set.Set) set.Set {
    if s == nil || other == nil {
        return NewSyncStrSet()
    }
    otherSet, ok := other.(*syncStrSet)
    if !ok {
        panic("should be *syncStrSet")
    }
    if otherSet == nil {
        return NewSyncStrSet()
    }
    unlock := lockTwoStrRead(s, otherSet)
    defer unlock()

    if len(s.m) == 0 || len(otherSet.m) == 0 {
        return NewSyncStrSet()
    }
    intersectSet := NewSyncStrSet()
    if len(s.m) > len(otherSet.m) {
        for key := range otherSet.m {
            if s.contains(key) {
                intersectSet.m[key] = struct{}{}
            }
        }
    } else {
        for key := range s.m {
            if otherSet.contains(key) {
                intersectSet.m[key] = struct{}{}
            }
        }
    }
    return intersectSet
}

// Difference 差集.
func (s *syncStrSet) Difference(other set.Set) set.Set {
    diffSet := NewSyncStrSet()
    if s == nil {
        return diffSet
    }
    var otherSet *syncStrSet
    if other != nil {
        var ok bool
        otherSet, ok = other.(*syncStrSet)
        if !ok {
            panic("should be *syncStrSet")
        }
    }
    if s == otherSet {
        return diffSet
    }
    unlock := lockTwoStrRead(s, otherSet)
    defer unlock()

    if len(s.m) == 0 {
        return diffSet
    }
    if otherSet == nil || len(otherSet.m) == 0 {
        for key := range s.m {
            diffSet.m[key] = struct{}{}
        }
    } else {
        for key := range s.m {
            if !otherSet.contains(key) {
                diffSet.m[key] = struct{}{}
            }
        }
    }
    return diffSet
}

// Union 并集
func (s *syncStrSet) Union(other set.Set) set.Set {
    var otherSet *syncStrSet
    if other != nil {
        var ok bool
        otherSet, ok = other.(*syncStrSet)
        if !ok {
            panic("should be *syncStrSet")
        }
    }
    unlock := lockTwoStrRead(s, otherSet)
    defer unlock()

    union := NewSyncStrSet()
    if s != nil && len(s.m) > 0 {
        for key := range s.m {
            union.m[key] = struct{}{}
        }
    }
    if otherSet != nil && otherSet != s && len(otherSet.m) > 0 {
        for key := range otherSet.m {
            union.m[key] = struct{}{}
        }
    }
    return union
}

// NewFromStrSlice 从切片生成
// Deprecated: 将丢弃, 请使用 sync_set.NewFromSlice
func NewFromStrSlice(strSlice []string) *syncStrSet {
    ret := &syncStrSet{m: make(map[string]struct{}, len(strSlice))}
    for index := range strSlice {
        ret.m[strSlice[index]] = struct{}{}
    }
    return ret
}

// Deprecated: 将丢弃, 请使用 sync_set.NewSyncSet
func NewSyncStrSet() *syncStrSet {
    return &syncStrSet{m: make(map[string]struct{})}
}
