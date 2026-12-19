package window

import (
    "sync"
    "time"
)

const (
    defaultBucketSize     = 10
    defaultBucketDuration = time.Millisecond * 100
)

// RollingPolicy 滑块
type (
    RollingPolicy struct {
        mu             sync.RWMutex
        window         Window
        size           int
        offset         int
        bucketDuration time.Duration
        lastAppendTime time.Time
    }
)

// Add 桶数据增 这里会触发滑动
func (r *RollingPolicy) Add(val uint64) {
    r.mu.Lock()
    defer r.mu.Unlock()
    rawMoveBucketCount := r.rawTimespan()
    if rawMoveBucketCount > 0 {
        moveBucketCount := int(min(rawMoveBucketCount, int64(r.size)))
        r.window.ResetBuckets((r.offset+1)%r.size, moveBucketCount)
        r.offset = (r.offset + moveBucketCount) % r.size
        r.lastAppendTime = r.lastAppendTime.Add(r.bucketDuration * time.Duration(rawMoveBucketCount))
    }
    r.window.Add(r.offset, val)
}

func (r *RollingPolicy) rawTimespan() int64 {
    elapsed := time.Since(r.lastAppendTime)
    if elapsed <= 0 {
        return 0
    }
    return int64(elapsed / r.bucketDuration)
}

// timespan 过了几个 bucket（上限截断在 r.size）
func (r *RollingPolicy) timespan() int {
    span := r.rawTimespan()
    if span > int64(r.size) {
        return r.size
    }
    return int(span)
}

// Reduce 统计所有采集完整的桶, 当前这个桶和跳过的桶不计算（当仅配置 1 个桶且未过期时统计该唯一桶）
func (r *RollingPolicy) Reduce(fn func(*Bucket)) {
    if fn == nil {
        return
    }
    r.mu.RLock()
    defer r.mu.RUnlock()
    moveBucketCount := r.timespan()
    if r.size == 1 {
        if moveBucketCount == 0 {
            r.window.Reduce(r.offset, 1, fn)
        }
        return
    }
    var statCount int
    if moveBucketCount == 0 {
        statCount = r.size - 1 // 没有移动的话，当前这个不要，因为当前这个还在采集中，还没采集满
    } else if moveBucketCount < r.size {
        // 跳过那些没有统计的, 和当前这一个
        statCount = r.size - moveBucketCount
    }
    if statCount > 0 {
        offset := (r.offset + moveBucketCount + 1) % r.size
        r.window.Reduce(offset, statCount, fn)
    }
}

// Summary 返回有效 bucket 数量之和
func (r *RollingPolicy) Summary() (accept uint64, count uint64) {
    r.Reduce(func(bucket *Bucket) {
        accept += bucket.Sum
        count += bucket.Count
    })
    return
}

func WithBucket(bucketSize int) Option {
    return func(o *options) {
        o.Bucket = bucketSize
    }
}

func WithBucketDuration(bucketDuration time.Duration) Option {
    return func(o *options) {
        o.BucketDuration = bucketDuration
    }
}

func NewRollingPolicy(opts ...Option) *RollingPolicy {
    opt := options{
        BucketDuration: defaultBucketDuration,
        Bucket:         defaultBucketSize,
    }

    for _, o := range opts {
        if o != nil {
            o(&opt)
        }
    }
    if opt.Bucket <= 0 {
        opt.Bucket = defaultBucketSize
    }
    if opt.BucketDuration <= 0 {
        opt.BucketDuration = defaultBucketDuration
    }

    return &RollingPolicy{
        window:         NewWindow(opt.Bucket),
        size:           opt.Bucket,
        bucketDuration: opt.BucketDuration,
        lastAppendTime: time.Now(),
    }
}
