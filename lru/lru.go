/*
Author ：zaniu(zzaniu@126.com)
Time   ：2022/1/11 11:47
Desc   : 最近最少使用(最长时间)淘汰算法(Least Recently Used), LRU是淘汰最长时间没有被使用的

    ......................我佛慈悲......................

                           _oo0oo_
                          o8888888o
                          88" . "88
                          (| -_- |)
                          0\  =  /0
                        ___/`---'\___
                      .' \\|     |// '.
                     / \\|||  :  |||// \
                    / _||||| -卍-|||||- \
                   |   | \\\  -  /// |   |
                   | \_|  ''\---/''  |_/ |
                   \  .-\__  '-'  ___/-. /
                 ___'. .'  /--.--\  `. .'___
              ."" '<  `.___\_<|>_/___.' >' "".
             | | :  `- \`.;`\ _ /`;.`/ - ` : | |
             \  \ `_.   \_ __\ /__ _/   .-` /  /
         =====`-.____`.___ \_____/___.-`___.-'=====
                           `=---='

    ..................佛祖保佑, 永无BUG...................

*/

package lru

import (
    "container/list"
    "sync"
)

type (
    NewLruElement func(interface{}) *Element

    Lru interface {
        length() int
        push(*Element) *list.Element
        Get(interface{}, NewLruElement) *Element
        moveToFront(*list.Element)
        clean() interface{}
    }

    Element struct {
        Key interface{}
        Val interface{}
    }

    lruEntry struct {
        key interface{}
        ele *Element
    }

    lru struct {
        mu           sync.Mutex
        lruMaxLength int
        list         *list.List
        m            map[interface{}]*list.Element
    }
)

// Get 获取一个元素, 如果没有的话就用 NewLruElement 新建一个。
// 如果已经超容量了, 就会触发清理, 将最近最少使用的元素移除。
// Get 命中时会修改双向链表顺序，因此全程持有互斥锁以保证并发安全。
func (r *lru) Get(i interface{}, fn NewLruElement) *Element {
    r.mu.Lock()
    defer r.mu.Unlock()

    if r.lruMaxLength <= 0 {
        if fn == nil {
            return nil
        }
        return fn(i)
    }

    if element, exists := r.m[i]; exists {
        r.moveToFront(element)
        return element.Value.(*lruEntry).ele
    }

    if fn == nil {
        return nil
    }
    ele := fn(i)
    if ele == nil {
        return nil
    }
    if r.list != nil {
        element := r.list.PushFront(&lruEntry{key: i, ele: ele})
        r.m[i] = element
        if evicted := r.clean(); evicted != nil {
            if entry, ok := evicted.(*lruEntry); ok {
                delete(r.m, entry.key)
            }
        }
    }
    return ele
}

// length 链表长度
func (r *lru) length() int {
    if r.list == nil {
        return 0
    }
    return r.list.Len()
}

// push 存数据
func (r *lru) push(ele *Element) *list.Element {
    if r.list == nil {
        return nil
    }
    return r.list.PushFront(ele)
}

// moveToFront 移动到链表头
func (r *lru) moveToFront(e *list.Element) {
    if r.list == nil || e == nil {
        return
    }
    r.list.MoveToFront(e)
}

// clean 执行清理, 删除链表尾的数据（调用方需已持有 r.mu）
func (r *lru) clean() interface{} {
    if r.list == nil || r.length() <= r.lruMaxLength {
        return nil
    }
    return r.list.Remove(r.list.Back())
}

// NewLru 创建一个固定容量的并发安全 LRU 缓存。
// mThresholdFactor 参数保留用于向后兼容。
func NewLru(lruMaxLength int, mThresholdFactor float32) Lru {
    _ = mThresholdFactor
    initCap := lruMaxLength + 1
    if initCap < 0 {
        initCap = 0
    }
    return &lru{
        lruMaxLength: lruMaxLength,
        list:         list.New(),
        m:            make(map[interface{}]*list.Element, initCap),
    }
}
