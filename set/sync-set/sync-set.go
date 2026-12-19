package sync_set

import (
    "bytes"
    "fmt"
    "sync"
    "unsafe"
)

// SyncSet 保证并发安全
type SyncSet[T comparable] struct {
    sync.RWMutex
    M map[T]struct{}
}

func lockTwoRead[T comparable](a, b *SyncSet[T]) func() {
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

func (s *SyncSet[T]) Contains(key T) bool {
    if s == nil {
        return false
    }
    s.RLock()
    defer s.RUnlock()
    return s.contains(key)
}

func (s *SyncSet[T]) contains(key T) bool {
    if s == nil {
        return false
    }
    _, exists := s.M[key]
    return exists
}

func (s *SyncSet[T]) Add(key T) bool {
    if s == nil {
        return false
    }
    if s.Contains(key) {
        return false
    }
    s.Lock()
    defer s.Unlock()
    if s.M == nil {
        s.M = make(map[T]struct{})
    }
    if _, exists := s.M[key]; exists {
        return false
    }
    s.M[key] = struct{}{}
    return true
}

func (s *SyncSet[T]) Remove(key T) {
    if s == nil {
        return
    }
    if !s.Contains(key) {
        return
    }
    s.Lock()
    defer s.Unlock()
    delete(s.M, key)
}

func (s *SyncSet[T]) Len() int {
    if s == nil {
        return 0
    }
    s.RLock()
    defer s.RUnlock()
    return len(s.M)
}

func (s *SyncSet[T]) IsEmpty() bool {
    if s == nil {
        return true
    }
    s.RLock()
    defer s.RUnlock()
    return s.isEmpty()
}

func (s *SyncSet[T]) isEmpty() bool {
    if s == nil {
        return true
    }
    return len(s.M) == 0
}

func (s *SyncSet[T]) Clear() {
    if s == nil {
        return
    }
    s.Lock()
    defer s.Unlock()
    if s.isEmpty() {
        return
    }
    s.M = make(map[T]struct{})
}

func (s *SyncSet[T]) Elements() []T {
    if s == nil {
        return []T{}
    }
    s.RLock()
    defer s.RUnlock()
    if s.isEmpty() {
        return []T{}
    }
    snapshot := make([]T, 0, len(s.M))
    for key := range s.M {
        snapshot = append(snapshot, key)
    }
    return snapshot
}

// Iter 基于当前集合快照遍历元素并在锁外执行回调，允许回调内安全修改集合；
// 回调返回非 nil 错误时提前终止遍历并返回该错误。
func (s *SyncSet[T]) Iter(fn func(key T) error) error {
    if s == nil || fn == nil {
        return nil
    }
    snapshot := s.Elements()
    for _, key := range snapshot {
        if err := fn(key); err != nil {
            return err
        }
    }
    return nil
}

func (s *SyncSet[T]) String() string {
    if s == nil {
        return "nil"
    }
    s.RLock()
    defer s.RUnlock()
    var buf bytes.Buffer
    buf.WriteString("SyncSet{")
    flag := true
    for k := range s.M {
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

func (s *SyncSet[T]) rawContainer() map[T]struct{} {
    return s.M
}

// Same 是否相同, 指所包含的元素是否都一致（两个空集视为相同）。
func (s *SyncSet[T]) Same(otherSet *SyncSet[T]) bool {
    if s == nil || otherSet == nil {
        return false
    }
    if s == otherSet {
        return true
    }
    unlock := lockTwoRead(s, otherSet)
    defer unlock()

    if len(s.M) != len(otherSet.M) {
        return false
    }
    for key := range s.M {
        if _, exists := otherSet.M[key]; !exists {
            return false
        }
    }
    return true
}

// Intersect 交集.
func (s *SyncSet[T]) Intersect(otherSet *SyncSet[T]) *SyncSet[T] {
    if s == nil || otherSet == nil {
        return NewSyncSet[T]()
    }
    unlock := lockTwoRead(s, otherSet)
    defer unlock()

    if len(s.M) == 0 || len(otherSet.M) == 0 {
        return NewSyncSet[T]()
    }
    intersectSet := NewSyncSet[T]()
    if len(s.M) > len(otherSet.M) {
        for key := range otherSet.M {
            if s.contains(key) {
                intersectSet.M[key] = struct{}{}
            }
        }
    } else {
        for key := range s.M {
            if otherSet.contains(key) {
                intersectSet.M[key] = struct{}{}
            }
        }
    }
    return intersectSet
}

// Difference 差集.
func (s *SyncSet[T]) Difference(otherSet *SyncSet[T]) *SyncSet[T] {
    diffSet := NewSyncSet[T]()
    if s == nil {
        return diffSet
    }
    if s == otherSet {
        return diffSet
    }
    unlock := lockTwoRead(s, otherSet)
    defer unlock()

    if len(s.M) == 0 {
        return diffSet
    }
    if otherSet == nil || len(otherSet.M) == 0 {
        for key := range s.M {
            diffSet.M[key] = struct{}{}
        }
    } else {
        for key := range s.M {
            if !otherSet.contains(key) {
                diffSet.M[key] = struct{}{}
            }
        }
    }
    return diffSet
}

// Union 并集
func (s *SyncSet[T]) Union(otherSet *SyncSet[T]) *SyncSet[T] {
    unlock := lockTwoRead(s, otherSet)
    defer unlock()

    union := NewSyncSet[T]()
    if s != nil && len(s.M) > 0 {
        for key := range s.M {
            union.M[key] = struct{}{}
        }
    }
    if otherSet != nil && otherSet != s && len(otherSet.M) > 0 {
        for key := range otherSet.M {
            union.M[key] = struct{}{}
        }
    }
    return union
}

// NewFromSlice 从切片生成
func NewFromSlice[T comparable](slice []T) *SyncSet[T] {
    ret := &SyncSet[T]{M: make(map[T]struct{}, len(slice))}
    for index := range slice {
        ret.M[slice[index]] = struct{}{}
    }
    return ret
}

func NewSyncSet[T comparable]() *SyncSet[T] {
    return &SyncSet[T]{M: make(map[T]struct{})}
}

func NewSyncSetWithLength[T comparable](length int) *SyncSet[T] {
    if length < 0 {
        length = 0
    }
    return &SyncSet[T]{M: make(map[T]struct{}, length)}
}
