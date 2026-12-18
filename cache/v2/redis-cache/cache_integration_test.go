package redis_cache

import (
    "context"
    "errors"
    "net"
    "os"
    "testing"
    "time"

    "github.com/Zzaniu/tool/cache/v2"
    "github.com/go-basic/uuid"
    "github.com/redis/go-redis/v9"
)

// 将 REDIS_CACHE_TEST_ADDR 设置为独立的本地回环地址 Redis（如 127.0.0.1:6379）以运行集成测试。
// 测试仅操作唯一前缀 key 并在结束后清理，不会清空数据库。
func TestRedisCacheIntegration(t *testing.T) {
    addr := os.Getenv("REDIS_CACHE_TEST_ADDR")
    if addr == "" {
        t.Skip("REDIS_CACHE_TEST_ADDR is not set")
    }
    host, _, err := net.SplitHostPort(addr)
    if err != nil || !net.ParseIP(host).IsLoopback() {
        t.Fatal("REDIS_CACHE_TEST_ADDR must be a loopback IP and port")
    }

    client := redis.NewClient(&redis.Options{
        Addr:         addr,
        MaxRetries:   -1,
        DialTimeout:  time.Second,
        ReadTimeout:  time.Second,
        WriteTimeout: time.Second,
    })
    defer client.Close()

    ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
    defer cancel()

    prefix := "tool:test:redis-cache:" + uuid.New() + ":"
    k1, k2, k3 := prefix+"1", prefix+"2", prefix+"3"
    defer client.Del(context.Background(), k1, k2, k3)

    c := NewRedisCache(client,
        WithDefaultTimeout(30*time.Second),
        WithDefaultRandomTimeout(5*time.Second),
        WithNotFoundTTL(10*time.Second),
        WithDelayedDoubleDelete(50*time.Millisecond),
    )
    defer func() {
        closeCtx, closeCancel := context.WithTimeout(context.Background(), 2*time.Second)
        defer closeCancel()
        _ = c.Close(closeCtx)
    }()

    // Get miss -> load -> hit
    v, err := c.Get(ctx, k1, func(context.Context) (string, error) { return "val-1", nil })
    if err != nil || v != "val-1" {
        t.Fatalf("Get miss = %q, %v", v, err)
    }
    v, err = c.Get(ctx, k1, func(context.Context) (string, error) {
        t.Fatal("loader should not run on hit")
        return "", nil
    })
    if err != nil || v != "val-1" {
        t.Fatalf("Get hit = %q, %v", v, err)
    }

    // NotFound caching
    if _, err := c.Get(ctx, k2, func(context.Context) (string, error) { return "", cache.ErrNotFound }); !errors.Is(err, cache.ErrNotFound) {
        t.Fatalf("Get NotFound = %v", err)
    }
    if _, err := c.Get(ctx, k2, func(context.Context) (string, error) {
        t.Fatal("loader should not run when NotFound placeholder is cached")
        return "", nil
    }); !errors.Is(err, cache.ErrNotFound) {
        t.Fatalf("Get cached NotFound = %v", err)
    }

    // MGet mixed statuses
    items, err := c.MGet(ctx, k1, k2, k3)
    if err != nil {
        t.Fatalf("MGet failed: %v", err)
    }
    if !items[k1].Hit() || items[k1].Value != "val-1" || !items[k2].NotFound() || !items[k3].Miss() {
        t.Fatalf("unexpected MGet items: %+v", items)
    }

    // Delayed double delete + Close closes instance
    if ok, err := c.Del(ctx, k1); err != nil || !ok {
        t.Fatalf("Del k1 = %v, %v", ok, err)
    }
    if err := client.Set(ctx, k1, "stale", 10*time.Second).Err(); err != nil {
        t.Fatalf("inject stale failed: %v", err)
    }
    if err := c.Close(ctx); err != nil {
        t.Fatalf("Close failed: %v", err)
    }
    if _, err := client.Get(ctx, k1).Result(); !errors.Is(err, redis.Nil) {
        t.Fatalf("expected k1 deleted by delayed double delete, got err=%v", err)
    }
    if _, err := c.Get(ctx, k1, func(context.Context) (string, error) { return "x", nil }); !errors.Is(err, cache.ErrClosed) {
        t.Fatalf("Get after Close = %v, want ErrClosed", err)
    }
}
