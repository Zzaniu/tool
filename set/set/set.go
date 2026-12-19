package set

import (
    "bytes"
    "fmt"
)

// Set 不保证并发安全
type Set[T comparable] struct {
    M map[T]struct{}
}

// Contains 是否包含元素
func (s *Set[T]) Contains(key T) bool {
    if s == nil {
        return false
    }
    _, exists := s.M[key]
    return exists
}

// Add 添加元素
func (s *Set[T]) Add(key T) bool {
    if s == nil {
        return false
    }
    if s.M == nil {
        s.M = make(map[T]struct{})
    }
    if _, exists := s.M[key]; exists {
        return false
    }
    s.M[key] = struct{}{}
    return true
}

func (s *Set[T]) add(key T) {
    if s.M == nil {
        s.M = make(map[T]struct{})
    }
    s.M[key] = struct{}{}
}

// Remove 删除元素
func (s *Set[T]) Remove(key T) {
    if s == nil {
        return
    }
    delete(s.M, key)
}

// Len 长度
func (s *Set[T]) Len() int {
    if s == nil {
        return 0
    }
    return len(s.M)
}

// IsEmpty 是否为空
func (s *Set[T]) IsEmpty() bool {
    return s.Len() == 0
}

// Clear 清空
func (s *Set[T]) Clear() {
    if s == nil {
        return
    }
    s.M = make(map[T]struct{})
}

// Elements 所有元素
func (s *Set[T]) Elements() []T {
    if s == nil {
        return []T{}
    }
    ret := make([]T, 0, len(s.M))
    for key := range s.M {
        ret = append(ret, key)
    }
    return ret
}

func (s *Set[T]) Iter(fn func(key T) error) error {
    if s == nil || fn == nil {
        return nil
    }
    for key := range s.M {
        if err := fn(key); err != nil {
            return err
        }
    }
    return nil
}

func (s *Set[T]) String() string {
    if s == nil {
        return "nil"
    }
    var buf bytes.Buffer
    buf.WriteString("Set{")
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

// Same 是否相同（两个空集视为相同）
func (s *Set[T]) Same(other *Set[T]) bool {
    if s == nil || other == nil {
        return false
    }
    if s == other {
        return true
    }
    if len(s.M) != len(other.M) {
        return false
    }
    for k := range other.M {
        if _, exists := s.M[k]; !exists {
            return false
        }
    }
    return true
}

// Intersect 交集
func (s *Set[T]) Intersect(other *Set[T]) *Set[T] {
    if s == nil || other == nil || len(s.M) == 0 || len(other.M) == 0 {
        return NewSet[T]()
    }
    intersectSet := NewSet[T]()
    if len(s.M) > len(other.M) {
        for k := range other.M {
            if s.Contains(k) {
                intersectSet.add(k)
            }
        }
    } else {
        for k := range s.M {
            if other.Contains(k) {
                intersectSet.add(k)
            }
        }
    }
    return intersectSet
}

// Difference 差集
func (s *Set[T]) Difference(other *Set[T]) *Set[T] {
    diffSet := NewSet[T]()
    if s == nil || s == other {
        return diffSet
    }
    if other == nil || len(other.M) == 0 {
        for v := range s.M {
            diffSet.add(v)
        }
    } else {
        for v := range s.M {
            if !other.Contains(v) {
                diffSet.add(v)
            }
        }
    }
    return diffSet
}

// Union 并集
func (s *Set[T]) Union(other *Set[T]) *Set[T] {
    union := NewSet[T]()
    if s != nil {
        for v := range s.M {
            union.add(v)
        }
    }
    if other != nil && other != s {
        for v := range other.M {
            union.add(v)
        }
    }
    return union
}

// NewFromSlice 从切片生成
func NewFromSlice[T comparable](slice []T) *Set[T] {
    ret := &Set[T]{M: make(map[T]struct{}, len(slice))}
    for index := range slice {
        ret.add(slice[index])
    }
    return ret
}

func NewSet[T comparable]() *Set[T] {
    return &Set[T]{M: make(map[T]struct{})}
}

func NewSetWithLength[T comparable](length int) *Set[T] {
    if length < 0 {
        length = 0
    }
    return &Set[T]{M: make(map[T]struct{}, length)}
}
