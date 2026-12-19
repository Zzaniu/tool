package str_set

import (
    "bytes"
    "fmt"
    "github.com/Zzaniu/tool/set"
)

var (
    _ set.Set = &strSet{}
)

// strSet 不保证并发安全
// Deprecated: 将丢弃, 请使用 set.Set
type strSet map[string]struct{}

// Contains 是否包含元素
func (s *strSet) Contains(key string) bool {
    if s == nil {
        return false
    }
    _, exists := (*s)[key]
    return exists
}

// Add 添加元素
func (s *strSet) Add(key string) bool {
    if s == nil {
        return false
    }
    if *s == nil {
        *s = make(map[string]struct{})
    }
    if _, exists := (*s)[key]; exists {
        return false
    }
    (*s)[key] = struct{}{}
    return true
}

func (s *strSet) add(key string) {
    if *s == nil {
        *s = make(map[string]struct{})
    }
    (*s)[key] = struct{}{}
}

// Remove 删除元素
func (s *strSet) Remove(key string) {
    if s == nil {
        return
    }
    delete(*s, key)
}

// Len 长度
func (s *strSet) Len() int {
    if s == nil {
        return 0
    }
    return len(*s)
}

// IsEmpty 是否为空
func (s *strSet) IsEmpty() bool {
    return s.Len() == 0
}

// Clear 清空
func (s *strSet) Clear() {
    if s == nil {
        return
    }
    *s = make(map[string]struct{})
}

// Elements 所有元素
func (s *strSet) Elements() []string {
    if s == nil {
        return []string{}
    }
    ret := make([]string, 0, len(*s))
    for key := range *s {
        ret = append(ret, key)
    }
    return ret
}

func (s *strSet) String() string {
    if s == nil {
        return "nil"
    }
    var buf bytes.Buffer
    buf.WriteString("StrSet{")
    flag := true
    for k := range *s {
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

// Same 是否相同
func (s *strSet) Same(other set.Set) bool {
    if s == nil || other == nil {
        return false
    }
    if s.Len() != other.Len() {
        return false
    }
    elements := other.Elements()
    for index := range elements {
        if !s.Contains(elements[index]) {
            return false
        }
    }
    return true
}

// Union 并集
func (s *strSet) Union(other set.Set) set.Set {
    union := NewStrSet()
    if s != nil {
        for v := range *s {
            union.add(v)
        }
    }
    if other == nil {
        return union
    }
    elements := other.Elements()
    for index := range elements {
        union.add(elements[index])
    }
    return union
}

// Difference 差集
func (s *strSet) Difference(other set.Set) set.Set {
    diffSet := NewStrSet()
    if s == nil {
        return diffSet
    }
    if other == nil || other.Len() == 0 {
        for v := range *s {
            diffSet.add(v)
        }
    } else {
        for v := range *s {
            if !other.Contains(v) {
                diffSet.add(v)
            }
        }
    }
    return diffSet
}

// Intersect 交集
func (s *strSet) Intersect(other set.Set) set.Set {
    if s == nil || other == nil || s.Len() == 0 || other.Len() == 0 {
        return NewStrSet()
    }
    intersectSet := NewStrSet()
    elements := other.Elements()
    for index := range elements {
        if s.Contains(elements[index]) {
            intersectSet.add(elements[index])
        }
    }
    return intersectSet
}

// NewFromStrSlice 从切片生成
// Deprecated: 将丢弃, 请使用 set.NewFromSlice
func NewFromStrSlice(strSlice []string) *strSet {
    ret := make(strSet, len(strSlice))
    for index := range strSlice {
        ret[strSlice[index]] = struct{}{}
    }
    return &ret
}

// NewStrSet 生成
// Deprecated: 将丢弃, 请使用 set.NewSet
func NewStrSet() *strSet {
    ret := make(strSet)
    return &ret
}
