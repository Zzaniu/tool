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
        Get(interface{}, NewLruElement) *Element
        moveToFront(*list.Element)
        clean() *lruEntry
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

func (r *lru) getExisting(i interface{}) (*Element, bool) {
    r.mu.Lock()
    defer r.mu.Unlock()
    if element, exists := r.m[i]; exists {
        r.moveToFront(element)
        return element.Value.(*lruEntry).ele, true
    }
    return nil, false
}

// Get 获取一个元素, 如果没有的话就用 NewLruElement 在锁外新建并重新加锁二次检查后写入。
// 锁外执行 fn 可避免慢加载阻塞其他 key，也允许回调安全重入查询同一 LRU 的其他 key。
// 如果已经超容量了, 就会触发清理, 将最近最少使用的元素移除。
func (r *lru) Get(i interface{}, fn NewLruElement) *Element {
    if r.lruMaxLength <= 0 {
        if fn == nil {
            return nil
        }
        return fn(i)
    }

    if ele, exists := r.getExisting(i); exists {
        return ele
    }

    if fn == nil {
        return nil
    }
    ele := fn(i)
    if ele == nil {
        return nil
    }

    r.mu.Lock()
    defer r.mu.Unlock()
    if element, exists := r.m[i]; exists {
        r.moveToFront(element)
        return element.Value.(*lruEntry).ele
    }
    if r.list != nil {
        element := r.list.PushFront(&lruEntry{key: i, ele: ele})
        r.m[i] = element
        if evicted := r.clean(); evicted != nil {
            delete(r.m, evicted.key)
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

// moveToFront 移动到链表头
func (r *lru) moveToFront(e *list.Element) {
    if r.list == nil || e == nil {
        return
    }
    r.list.MoveToFront(e)
}

// clean 执行清理, 删除链表尾的数据（调用方需已持有 r.mu）
func (r *lru) clean() *lruEntry {
    if r.list == nil || r.length() <= r.lruMaxLength {
        return nil
    }
    return r.list.Remove(r.list.Back()).(*lruEntry)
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
