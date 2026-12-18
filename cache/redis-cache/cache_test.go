package redis_cache

import (
    "sync"
    "testing"

    "github.com/Zzaniu/tool/cache"
)

func TestLegacyInterfaceAndRandomConcurrency(t *testing.T) {
    var c cache.Cache = NewRedisCache(nil)
    rc, ok := c.(*redisCache)
    if !ok {
        t.Fatalf("unexpected concrete type: %T", c)
    }

    var wg sync.WaitGroup
    for range 32 {
        wg.Add(1)
        go func() {
            defer wg.Done()
            for range 100 {
                n := rc.random100()
                if n < redisExpireBase || n >= redisExpireBase+90 {
                    t.Errorf("random100() = %d, out of range [10, 100)", n)
                    return
                }
            }
        }()
    }
    wg.Wait()
}
