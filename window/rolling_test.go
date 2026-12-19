package window

import (
    "sync"
    "testing"
    "time"
)

func TestRollingPolicyInvalidOptionsAndSingleBucket(t *testing.T) {
    // Nil option and invalid bucket/duration fallback safely without panicking
    p := NewRollingPolicy(nil, WithBucket(0), WithBucketDuration(-time.Second))
    if p.size != defaultBucketSize || p.bucketDuration != defaultBucketDuration {
        t.Fatalf("fallback failed: size=%d dur=%v", p.size, p.bucketDuration)
    }
    p.Reduce(nil)

    // Single-bucket window must report data within current bucket and clear after expiration
    p1 := NewRollingPolicy(WithBucket(1), WithBucketDuration(time.Second))
    p1.Add(1)
    p1.Add(0)
    accept, count := p1.Summary()
    if accept != 1 || count != 2 {
        t.Fatalf("single bucket Summary = (%d, %d), want (1, 2)", accept, count)
    }
    // Deterministically advance past 1 bucket duration
    p1.mu.Lock()
    p1.lastAppendTime = p1.lastAppendTime.Add(-2 * time.Second)
    p1.mu.Unlock()
    accept, count = p1.Summary()
    if accept != 0 || count != 0 {
        t.Fatalf("expired single bucket Summary = (%d, %d), want (0, 0)", accept, count)
    }
}

func TestRollingPolicySlideAndExpire(t *testing.T) {
    // Deterministic boundary test covering moveBucketCount = 0, 1, 2, 3
    p := NewRollingPolicy(WithBucket(3), WithBucketDuration(time.Second))
    p.Add(1)
    p.Add(1)
    p.Add(0)

    // moveBucketCount == 0: current bucket is still collecting, excluded from summary
    if accept, count := p.Summary(); accept != 0 || count != 0 {
        t.Fatalf("current bucket Summary = (%d, %d), want (0, 0)", accept, count)
    }

    // moveBucketCount == 1: bucket 0 is complete and included
    p.mu.Lock()
    p.lastAppendTime = p.lastAppendTime.Add(-1500 * time.Millisecond)
    p.mu.Unlock()
    if accept, count := p.Summary(); accept != 2 || count != 3 {
        t.Fatalf("after 1 bucket slide Summary = (%d, %d), want (2, 3)", accept, count)
    }

    // moveBucketCount == 2: bucket 0 is still within 3-bucket window
    p.mu.Lock()
    p.lastAppendTime = p.lastAppendTime.Add(-time.Second)
    p.mu.Unlock()
    if accept, count := p.Summary(); accept != 2 || count != 3 {
        t.Fatalf("after 2 bucket slides Summary = (%d, %d), want (2, 3)", accept, count)
    }

    // moveBucketCount >= 3: entire window expired
    p.mu.Lock()
    p.lastAppendTime = p.lastAppendTime.Add(-time.Second)
    p.mu.Unlock()
    if accept, count := p.Summary(); accept != 0 || count != 0 {
        t.Fatalf("after full window expire Summary = (%d, %d), want (0, 0)", accept, count)
    }

    // Adding after long idle resets stale buckets cleanly
    p.Add(1)
    p.mu.Lock()
    p.lastAppendTime = p.lastAppendTime.Add(-1500 * time.Millisecond)
    p.mu.Unlock()
    if accept, count := p.Summary(); accept != 1 || count != 1 {
        t.Fatalf("after reset and new add Summary = (%d, %d), want (1, 1)", accept, count)
    }
}

func TestRollingPolicyConcurrentNoRace(t *testing.T) {
    p := NewRollingPolicy(WithBucket(5), WithBucketDuration(5*time.Millisecond))
    var wg sync.WaitGroup
    for i := range 8 {
        wg.Add(1)
        go func(id int) {
            defer wg.Done()
            for j := range 100 {
                if id%2 == 0 {
                    p.Add(uint64(j % 2))
                } else {
                    _, _ = p.Summary()
                }
            }
        }(i)
    }
    wg.Wait()
}
