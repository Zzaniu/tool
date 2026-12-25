// Package redis_cache 提供旧版基于 -410 软删除标记的 Redis 缓存实现。
//
// Deprecated: 该实现存在 -410 旧值覆盖与单次操作限制等已知缺陷，仅保留用于兼容历史服务，
// 新业务及升级迁移请使用 github.com/Zzaniu/tool/cache/v2/redis-cache。
//
// TODO: 这个方案有问题, 无法完全解决旧值被写入的风险.
//  具体如下:
//  1. A执行get,没有命中缓存, 执行f()去DB获取数据, 这个过程假设比较久
//  2. B执行store写入缓存, 发现不一致, 设置为-410
//  3. C执行get, 发现是-410, 直接删除缓存
//  4. A执行完f(), 将旧数据写入缓存
//  解决方案: 已在 cache/v2/redis-cache 中移除 -410 并支持标准 Cache-Aside 与可选异步延迟双删
package redis_cache

import (
    "context"
    "fmt"
    randv2 "math/rand/v2"
    "time"

    "github.com/Zzaniu/tool/cache"
    "github.com/Zzaniu/tool/zlog"
    "github.com/redis/go-redis/v9"
    "golang.org/x/sync/singleflight"
    "golang.org/x/xerrors"
)

const (
    invalidCacheCode  = "-410" // 无效的缓存
    redisOK           = "OK"
    redisBulkNum      = 100
    redisExpireBase   = 10
    // Deprecated: 请迁移至 github.com/Zzaniu/tool/cache/v2/redis-cache。
    TenMinute         = time.Minute * 10
    // Deprecated: 请迁移至 github.com/Zzaniu/tool/cache/v2/redis-cache。
    ThirtyMinute      = time.Minute * 30
    // Deprecated: 请迁移至 github.com/Zzaniu/tool/cache/v2/redis-cache。
    OneHour           = time.Hour
    // Deprecated: 请迁移至 github.com/Zzaniu/tool/cache/v2/redis-cache。
    TwelveHour        = time.Hour * 12
    // Deprecated: 请迁移至 github.com/Zzaniu/tool/cache/v2/redis-cache。
    OneDay            = OneHour * 24
    // Deprecated: 请迁移至 github.com/Zzaniu/tool/cache/v2/redis-cache。
    ThreeDay          = OneDay * 3
    // Deprecated: 请迁移至 github.com/Zzaniu/tool/cache/v2/redis-cache。
    SevenDay          = OneDay * 7
    // Deprecated: 请迁移至 github.com/Zzaniu/tool/cache/v2/redis-cache。
    SevenDayInt       = 60 * 60 * 24 * 7
    placeholderTime   = time.Minute
    redisGetScriptStr = `local ret = redis.call("GET", KEYS[1])
                            if ret == ARGV[1] then
                                redis.call("DEL", KEYS[1])
                            end
                            return ret`
    // 在 set 失败的时候, 返回值是 bool, 在 set 成功时, 需要用 .ok 来判断
    redisStoreScriptStr = `local invalidCode = ARGV[3]
                            local ret1 = redis.call("set", KEYS[1], ARGV[1], "px", ARGV[2], "nx")
                            if ret1 ~= false and ret1.ok == "OK" then
                                return 1
                            end
                            local val = redis.call("get", KEYS[1])
                            if val == ARGV[1] or val == invalidCode then
                                return 1
                            end
                            local ret2 = redis.call("set", KEYS[1], invalidCode, "px", ARGV[4])
                            if ret2 ~= false and ret2.ok == "OK" then
                                return 1
                            end
                            return 0`
)

var (
    redisGetScript   = redis.NewScript(redisGetScriptStr)
    redisStoreScript = redis.NewScript(redisStoreScriptStr)
)

type redisCache struct {
    singleFlight singleflight.Group
    client       redis.Cmdable
}

// NewRedisCache 实例化一个旧版缓存结构。
//
// Deprecated: 请迁移至 github.com/Zzaniu/tool/cache/v2/redis-cache。
func NewRedisCache(client redis.Cmdable) cache.Cache {
    return &redisCache{client: client}
}

// randomSecond100 10-100以内的随机时间秒
func (r *redisCache) randomSecond100() time.Duration {
    return time.Second * time.Duration(r.random100())
}

// random100 10-100以内的随机数（使用并发安全的 math/rand/v2 避免并发竞态 panic）
func (r *redisCache) random100() int {
    return redisExpireBase + randv2.IntN(90)
}

// store 存储 value, 使用 lua 脚本去处理, 不允许缓存不设置过期时间
// 1. 如果 set px nx 失败, 比对一下缓存里面和当前 value 是否一致, 不一致需要 set ex 设置成无效状态
// 2. 如果发现缓存里面的已经被设置为无效状态了或者 value 是一致的, 那么直接忽略
func (r *redisCache) store(ctx context.Context, key string, value interface{}, expiration time.Duration) (bool, error) {
    if len(key) == 0 {
        return false, nil
    }
    result, err := redisStoreScript.Run(ctx, r.client, []string{key}, value, int64(expiration/time.Millisecond), invalidCacheCode, int64(placeholderTime/time.Millisecond)).Result()
    if err != nil {
        return false, xerrors.Errorf("Store SetNX error: %w", err)
    }

    ret := result.(int64) == 1
    return ret, nil
}

// Get 获取 value, 使用 lua 脚本去处理, 如果缓存不存在, 直接返回, 如果缓存是 invalidCacheCode, 执行 del key.
// 如果在缓存中没有获取到数据, 则执行传入的函数去获取数据, 最后执行 set key value ex nx 存到缓存
func (r *redisCache) Get(ctx context.Context, key string, f func() (string, error), opts ...cache.Opts) (string, error) {
    doRet, err, _ := r.singleFlight.Do(fmt.Sprintf("Get:%s", key), func() (interface{}, error) {
        result, err := redisGetScript.Run(ctx, r.client, []string{key}, invalidCacheCode).Result()
        if err != nil && err != redis.Nil {
            return nil, xerrors.Errorf("Get EvalSha error: %w", err)
        }

        if err == redis.Nil || result.(string) == invalidCacheCode {
            result, err = f()
            if err != nil {
                return nil, err
            }

            opt := cache.Option{
                Timeout:       time.Duration(SevenDayInt) * time.Second,
                RandomTimeout: time.Duration(r.random100()) * time.Second,
            }

            for _, o := range opts {
                o(&opt)
            }

            ret, err := r.store(ctx, key, result, opt.Timeout+opt.RandomTimeout)
            if err != nil {
                return nil, err
            }

            if !ret {
                zlog.Warnf("设置缓存失败, key = %v, val = %v\n", key, result)
            }
        }

        return result, nil
    })

    if err != nil {
        return "", err
    }
    return doRet.(string), nil
}

// MGet 批量获取
func (r *redisCache) MGet(ctx context.Context, keys ...string) ([]interface{}, error) {
    keysLength := len(keys)
    if keysLength > redisBulkNum {
        return nil, xerrors.Errorf("一次最多操作 %d 个", redisBulkNum)
    }
    for i := 0; i < keysLength; i++ {
        if len(keys[i]) == 0 {
            return nil, xerrors.Errorf("第%d个key是空值", i)
        }
    }

    result, err := r.client.MGet(ctx, keys...).Result()
    if err != nil {
        return nil, xerrors.Errorf("MGet MGet error: %w", err)
    }
    return result, nil
}

// Del 软删除, 就是设置一下状态为 invalidCacheCode
func (r *redisCache) Del(ctx context.Context, key string) (bool, error) {
    doRet, err, _ := r.singleFlight.Do(fmt.Sprintf("Del:%s", key), func() (interface{}, error) {
        result, err := r.client.Set(ctx, key, invalidCacheCode, placeholderTime).Result()
        if err != nil {
            return false, xerrors.Errorf("Del Set error: %w", err)
        }
        return result == redisOK, nil
    })
    if err != nil {
        return false, err
    }
    return doRet.(bool), nil
}

// MDel 批量软删除
func (r *redisCache) MDel(ctx context.Context, keys ...string) ([]bool, error) {
    keysLength := len(keys)
    if keysLength > redisBulkNum {
        return nil, xerrors.Errorf("一次最多操作 %d 个", redisBulkNum)
    }
    for i := 0; i < keysLength; i++ {
        if len(keys[i]) == 0 {
            return nil, xerrors.Errorf("第%d个key是空值", i)
        }
    }

    pipeline := r.client.Pipeline()
    for _, key := range keys {
        pipeline.Set(ctx, key, invalidCacheCode, placeholderTime)
    }
    res, err := pipeline.Exec(ctx)
    if err != nil {
        return nil, xerrors.Errorf("MDel pipeline.Exec error: %w", err)
    }
    ret := make([]bool, 0, keysLength)
    for _, cmdRes := range res {
        // 处理方式和直接调用同样处理即可
        cmd, ok := cmdRes.(*redis.StatusCmd)
        if ok {
            val, err := cmd.Result()
            if err != nil {
                return nil, xerrors.Errorf("MDel pipeline.Exec error: %w", err)
            }
            ret = append(ret, val == redisOK)
        }
    }
    return ret, nil
}
