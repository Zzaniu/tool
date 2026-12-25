// Package redis_cache 提供基于 Redis 的 Cache-Aside 缓存实现，
// 支持引用计数 singleflight、可选异步延迟双删、可选 NotFound 空值防穿透及 Cluster 兼容批量操作。
package redis_cache

import (
    "context"
    "errors"
    "fmt"
    "log/slog"
    "math"
    randv2 "math/rand/v2"
    "reflect"
    "sync/atomic"
    "time"

    "github.com/Zzaniu/tool/cache/v2"
    "github.com/redis/go-redis/v9"
)

const (
    TenMinute    = time.Minute * 10
    ThirtyMinute = time.Minute * 30
    OneHour      = time.Hour
    TwelveHour   = time.Hour * 12
    OneDay       = OneHour * 24
    ThreeDay     = OneDay * 3
    SevenDay     = OneDay * 7

    // DefaultNotFoundPlaceholder 是开启空值防穿透时写入 Redis 的默认哨兵值。
    // 包含 NUL 字节以极大降低与常规业务字符串冲突的概率，可通过 WithNotFoundPlaceholder 自定义。
    DefaultNotFoundPlaceholder = "\x00__cache_not_found__\x00"

    defaultRandomTimeout       = 90 * time.Second
    defaultBatchSize           = 100
    defaultFlightTimeout       = 30 * time.Second
    defaultDelayedQueueSize    = 1024
    defaultDelayedWorkers      = 1
    defaultDelayedDeleteTimout = 2 * time.Second
    defaultDelayedMaxRetries   = 3
    defaultDelayedRetryBase    = 100 * time.Millisecond
    defaultDelayedRetryMax     = 5 * time.Second
)

// Option 用于配置 redisCache 实例级参数。
type Option func(*config)

type config struct {
    defaultTimeout       time.Duration
    defaultRandomTimeout time.Duration
    defaultNotFoundTTL   time.Duration
    notFoundPlaceholder  string
    fallbackOnCacheErr   bool
    batchSize            int
    flightTimeout        time.Duration
    onError              func(ctx context.Context, err error)
    delayedDeleteDelay   time.Duration
    delayedQueueSize     int
    delayedWorkers       int
    delayedDeleteTimeout time.Duration
    delayedMaxRetries    int
    delayedRetryBase     time.Duration
    delayedRetryMax      time.Duration
}

func defaultOnError(ctx context.Context, err error) {
    if err == nil {
        return
    }
    if ctx == nil {
        ctx = context.Background()
    }
    slog.Default().WarnContext(ctx, "redis cache non-fatal error", "err", err)
}

func defaultConfig() config {
    return config{
        defaultTimeout:       SevenDay,
        defaultRandomTimeout: defaultRandomTimeout,
        defaultNotFoundTTL:   0,
        notFoundPlaceholder:  DefaultNotFoundPlaceholder,
        fallbackOnCacheErr:   false,
        batchSize:            defaultBatchSize,
        flightTimeout:        defaultFlightTimeout,
        onError:              defaultOnError,
        delayedDeleteDelay:   0,
        delayedQueueSize:     defaultDelayedQueueSize,
        delayedWorkers:       defaultDelayedWorkers,
        delayedDeleteTimeout: defaultDelayedDeleteTimout,
        delayedMaxRetries:    defaultDelayedMaxRetries,
        delayedRetryBase:     defaultDelayedRetryBase,
        delayedRetryMax:      defaultDelayedRetryMax,
    }
}

// WithDefaultTimeout 设置默认基础过期时间（需 >= 1ms）。
func WithDefaultTimeout(d time.Duration) Option {
    return func(c *config) {
        c.defaultTimeout = d
    }
}

// WithDefaultRandomTimeout 设置实例级默认随机抖动上限；0 表示默认关闭随机抖动。
// 注意：未在单次调用中显式传 cache.WithRandomTimeout 时，默认抖动会自动收敛在本次基础 TTL 的 20% 以内
// （例如基础 TTL 为 5s、实例级默认抖动设为 3s 时，实际附加抖动在 [0, 1s)）；
// 若单次调用显式传 cache.WithRandomTimeout(3*time.Second) 则不受 20% 限制（附加 [0, 3s)），传 0 可关闭抖动。
func WithDefaultRandomTimeout(d time.Duration) Option {
    return func(c *config) {
        c.defaultRandomTimeout = d
    }
}

// WithNotFoundTTL 设置默认的 NotFound 空值缓存过期时间；0 表示默认关闭防穿透。
func WithNotFoundTTL(d time.Duration) Option {
    return func(c *config) {
        c.defaultNotFoundTTL = d
    }
}

// WithNotFoundPlaceholder 自定义 NotFound 空占位哨兵值；传入空字符串 "" 将禁用空占位识别与写入。
func WithNotFoundPlaceholder(placeholder string) Option {
    return func(c *config) {
        c.notFoundPlaceholder = placeholder
    }
}

// WithFallbackOnCacheError 设置 Get 读取 Redis 失败时是否默认降级回源。
func WithFallbackOnCacheError(enable bool) Option {
    return func(c *config) {
        c.fallbackOnCacheErr = enable
    }
}

// WithBatchSize 设置 MGet / MDel 每次 Pipeline 自动分批的最大 key 数量。
func WithBatchSize(size int) Option {
    return func(c *config) {
        if size > 0 {
            c.batchSize = size
        }
    }
}

// WithFlightTimeout 为单次 singleflight 回源设置独立上限超时（默认 30s）；
// 传入 0 表示不设默认超时上限，仅受等待方引用计数取消控制。
func WithFlightTimeout(d time.Duration) Option {
    return func(c *config) {
        if d >= 0 {
            c.flightTimeout = d
        }
    }
}

// WithOnError 设置非致命错误（回写失败、降级读错、延迟双删失败或队列满）的回调。
// 未配置时默认通过 slog.Default().WarnContext 记录告警；传入 nil 可显式关闭默认日志输出。
func WithOnError(fn func(ctx context.Context, err error)) Option {
    return func(c *config) {
        c.onError = fn
    }
}

// WithDelayedDoubleDelete 开启异步延迟双删并设置默认二次删除延迟；<= 0 表示关闭（默认关闭）。
// 超过 cache.MaxDelayedDeleteDelay（30s）时自动截断为 cache.MaxDelayedDeleteDelay。
// 开启后请在应用退出时调用 Close(ctx) 排空队列并释放后台协程。
func WithDelayedDoubleDelete(delay time.Duration) Option {
    return func(c *config) {
        c.delayedDeleteDelay = min(delay, cache.MaxDelayedDeleteDelay)
    }
}

// WithDelayedDeleteQueueSize 设置延迟双删有界堆允许同时排队的唯一 key 数量上限（默认 1024）。
func WithDelayedDeleteQueueSize(size int) Option {
    return func(c *config) {
        if size > 0 {
            c.delayedQueueSize = size
        }
    }
}

// WithDelayedDeleteWorkers 设置延迟双删后台 worker 数量（默认 1）。
func WithDelayedDeleteWorkers(n int) Option {
    return func(c *config) {
        if n > 0 {
            c.delayedWorkers = n
        }
    }
}

// WithDelayedDeleteTimeout 设置单次异步二次删除传入 redis.Cmdable 的上下文期限（默认 2s）。
// 底层网络读写是否受该期限约束取决于外部 Redis 客户端配置（如 go-redis 的 ContextTimeoutEnabled、读写超时与重试设置）。
func WithDelayedDeleteTimeout(d time.Duration) Option {
    return func(c *config) {
        if d > 0 {
            c.delayedDeleteTimeout = d
        }
    }
}

// WithDelayedDeleteMaxRetries 设置延迟双删失败时的最大重试次数（默认 3）；0 表示关闭重试。
func WithDelayedDeleteMaxRetries(n int) Option {
    return func(c *config) {
        if n >= 0 {
            c.delayedMaxRetries = n
        }
    }
}

// WithDelayedDeleteRetryBackoff 设置延迟双删失败重试的初始退避与最大退避上限（默认 100ms / 5s）。
// base > 0 时生效；若 max < base 则自动对齐为 base。
func WithDelayedDeleteRetryBackoff(base, max time.Duration) Option {
    return func(c *config) {
        if base > 0 {
            c.delayedRetryBase = base
            if max < base {
                c.delayedRetryMax = base
            } else {
                c.delayedRetryMax = max
            }
        }
    }
}

type redisCache struct {
    client  redis.Cmdable
    cfg     config
    closed  atomic.Bool
    flight  flightGroup
    delayed *delayedDeleter
}

var _ cache.Cache = (*redisCache)(nil)

// NewRedisCache 创建一个基于 go-redis/v9 的缓存实例。
// 会识别 nil 及 typed-nil client，避免后续方法调用发生空指针 panic。
func NewRedisCache(client redis.Cmdable, opts ...Option) cache.Cache {
    if isNilClient(client) {
        client = nil
    }

    cfg := defaultConfig()
    for _, opt := range opts {
        if opt != nil {
            opt(&cfg)
        }
    }

    r := &redisCache{
        client: client,
        cfg:    cfg,
    }

    if cfg.delayedDeleteDelay > 0 && client != nil {
        r.delayed = newDelayedDeleter(cfg, r.execDelChunk)
    }

    return r
}

func (r *redisCache) checkReady(ctx context.Context) error {
    if r.client == nil {
        return cache.ErrInvalidClient
    }
    if ctx == nil {
        return cache.ErrInvalidContext
    }
    if r.closed.Load() {
        return cache.ErrClosed
    }
    return nil
}

func (r *redisCache) Get(ctx context.Context, key string, loader cache.Loader, opts ...cache.Opts) (string, error) {
    if err := r.checkReady(ctx); err != nil {
        return "", err
    }
    if key == "" {
        return "", cache.ErrInvalidKey
    }
    if loader == nil {
        return "", cache.ErrInvalidLoader
    }

    callOpt, err := r.resolveOptions(opts...)
    if err != nil {
        return "", err
    }

    val, err := r.client.Get(ctx, key).Result()
    if err == nil {
        if r.isNotFoundPlaceholder(val) {
            return "", cache.ErrNotFound
        }
        return val, nil
    }

    if !errors.Is(err, redis.Nil) {
        wrapped := fmt.Errorf("redis cache get %q: %w", key, err)
        if !callOpt.FallbackOnCacheErr {
            return "", wrapped
        }
        r.reportError(ctx, wrapped)
    }

    // 同 key 并发回源会合并到首个触发 flight 的调用上，写回 TTL / NotFoundTTL 以首个调用选项为准。
    return r.flight.Do(ctx, key, r.cfg.flightTimeout, func(flightCtx context.Context) (string, error) {
        loaded, loadErr := loader(flightCtx)
        // 若回源期间 flight 已超时或全员取消，放弃写回缓存，防止迟到的旧任务污染缓存。
        if ctxErr := flightCtx.Err(); ctxErr != nil {
            return "", ctxErr
        }
        if loadErr != nil {
            if errors.Is(loadErr, cache.ErrNotFound) {
                if callOpt.NotFoundTTL > 0 && r.cfg.notFoundPlaceholder != "" {
                    nfTTL := computeNotFoundTTL(callOpt.NotFoundTTL, callOpt.RandomTimeout)
                    // 使用 SetNX 避免慢回源的空占位覆盖并发 Set 写入的有效新值。
                    if setErr := r.client.SetNX(flightCtx, key, r.cfg.notFoundPlaceholder, nfTTL).Err(); setErr != nil {
                        r.reportError(flightCtx, fmt.Errorf("redis cache setnx not-found placeholder %q: %w", key, setErr))
                    }
                }
                return "", loadErr
            }
            return "", loadErr
        }

        if r.isNotFoundPlaceholder(loaded) {
            r.reportError(flightCtx, fmt.Errorf("redis cache setnx %q: %w", key, cache.ErrPlaceholderConflict))
            return loaded, nil
        }

        ttl := computeTTL(callOpt.Timeout, callOpt.RandomTimeout)
        // 使用 SetNX 避免慢回源旧值覆盖并发 Set 写入的新值；主动刷新请使用 Set。
        if setErr := r.client.SetNX(flightCtx, key, loaded, ttl).Err(); setErr != nil {
            r.reportError(flightCtx, fmt.Errorf("redis cache setnx %q: %w", key, setErr))
        }
        return loaded, nil
    })
}

func (r *redisCache) Set(ctx context.Context, key string, value string, opts ...cache.Opts) error {
    if err := r.checkReady(ctx); err != nil {
        return err
    }
    if key == "" {
        return cache.ErrInvalidKey
    }

    callOpt, err := r.resolveOptions(opts...)
    if err != nil {
        return err
    }

    if r.isNotFoundPlaceholder(value) {
        return fmt.Errorf("redis cache set %q: %w", key, cache.ErrPlaceholderConflict)
    }

    ttl := computeTTL(callOpt.Timeout, callOpt.RandomTimeout)
    if err := r.client.Set(ctx, key, value, ttl).Err(); err != nil {
        return fmt.Errorf("redis cache set %q: %w", key, err)
    }
    return nil
}

// MGet 批量读取缓存并区分命中、未命中与 NotFound 空占位。
// 作为只读操作，任一 key 或批次出错时返回 (nil, err)，避免调用方误用不完整结果。
func (r *redisCache) MGet(ctx context.Context, keys ...string) (map[string]cache.Item, error) {
    if err := r.checkReady(ctx); err != nil {
        return nil, err
    }
    if len(keys) == 0 {
        return map[string]cache.Item{}, nil
    }

    uniqueKeys, err := validateAndDedupKeys(keys)
    if err != nil {
        return nil, err
    }

    result := make(map[string]cache.Item, len(uniqueKeys))
    for start := 0; start < len(uniqueKeys); start += r.cfg.batchSize {
        end := min(start+r.cfg.batchSize, len(uniqueKeys))
        chunk := uniqueKeys[start:end]

        pipe := r.client.Pipeline()
        cmds := make([]*redis.StringCmd, len(chunk))
        for i, key := range chunk {
            cmds[i] = pipe.Get(ctx, key)
        }

        _, execErr := pipe.Exec(ctx)
        for i, cmd := range cmds {
            val, cmdErr := cmd.Result()
            if errors.Is(cmdErr, redis.Nil) {
                result[chunk[i]] = cache.Item{Status: cache.StatusMiss}
                continue
            }
            if cmdErr != nil {
                return nil, fmt.Errorf("redis cache mget %q: %w", chunk[i], cmdErr)
            }
            if r.isNotFoundPlaceholder(val) {
                result[chunk[i]] = cache.Item{Status: cache.StatusNotFound}
                continue
            }
            result[chunk[i]] = cache.Item{Value: val, Status: cache.StatusHit}
        }
        if execErr != nil && !errors.Is(execErr, redis.Nil) {
            return nil, fmt.Errorf("redis cache mget pipeline: %w", execErr)
        }
    }

    return result, nil
}

func (r *redisCache) Del(ctx context.Context, key string, opts ...cache.DelOpts) (bool, error) {
    if err := r.checkReady(ctx); err != nil {
        return false, err
    }
    if key == "" {
        return false, cache.ErrInvalidKey
    }
    delay, err := r.resolveDelDelay(opts...)
    if err != nil {
        return false, err
    }

    deleted, err := r.client.Del(ctx, key).Result()
    if err != nil {
        return false, fmt.Errorf("redis cache del %q: %w", key, err)
    }

    if delay > 0 {
        r.delayed.Enqueue(ctx, []string{key}, delay)
    }
    return deleted > 0, nil
}

// MDel 批量删除缓存 key，返回已确认删除的数量。
// 中途出错时仍会累计本批其余已确认删除的数量并对执行成功的 key（含返回 0）投递延迟双删；
// 若网络异常导致部分命令结果未知，计数仅覆盖已确认的结果。
func (r *redisCache) MDel(ctx context.Context, keys []string, opts ...cache.DelOpts) (int64, error) {
    if err := r.checkReady(ctx); err != nil {
        return 0, err
    }
    delay, err := r.resolveDelDelay(opts...)
    if err != nil {
        return 0, err
    }
    if len(keys) == 0 {
        return 0, nil
    }

    uniqueKeys, err := validateAndDedupKeys(keys)
    if err != nil {
        return 0, err
    }

    var totalDeleted int64
    for start := 0; start < len(uniqueKeys); start += r.cfg.batchSize {
        end := min(start+r.cfg.batchSize, len(uniqueKeys))
        chunk := uniqueKeys[start:end]

        deleted, succeeded, chunkErr := r.delChunk(ctx, chunk, delay > 0)
        totalDeleted += deleted
        if delay > 0 && len(succeeded) > 0 {
            r.delayed.Enqueue(ctx, succeeded, delay)
        }
        if chunkErr != nil {
            return totalDeleted, chunkErr
        }
    }

    return totalDeleted, nil
}

// Close 关闭当前缓存实例并排空后台延迟双删队列（如已开启），不关闭外部传入的 Redis client。
// 关闭后后续调用 Get/Set/MGet/Del/MDel 均返回 cache.ErrClosed；重复调用幂等安全。
func (r *redisCache) Close(ctx context.Context) error {
    if ctx == nil {
        return cache.ErrInvalidContext
    }
    r.closed.Store(true)
    if r.delayed == nil {
        return nil
    }
    return r.delayed.Close(ctx)
}

func (r *redisCache) delChunk(ctx context.Context, keys []string, collectSucceeded bool) (int64, []string, error) {
    pipe := r.client.Pipeline()
    cmds := make([]*redis.IntCmd, len(keys))
    for i, key := range keys {
        cmds[i] = pipe.Del(ctx, key)
    }

    _, execErr := pipe.Exec(ctx)
    var (
        total     int64
        succeeded []string
        firstErr  error
    )
    if collectSucceeded {
        succeeded = make([]string, 0, len(keys))
    }
    for i, cmd := range cmds {
        n, err := cmd.Result()
        if err != nil {
            if firstErr == nil {
                firstErr = fmt.Errorf("redis cache mdel %q: %w", keys[i], err)
            }
            continue
        }
        total += n
        if collectSucceeded {
            succeeded = append(succeeded, keys[i])
        }
    }
    if firstErr == nil && execErr != nil {
        firstErr = fmt.Errorf("redis cache mdel pipeline: %w", execErr)
        succeeded = nil
    }
    return total, succeeded, firstErr
}

func (r *redisCache) execDelChunk(ctx context.Context, keys []string) error {
    if len(keys) == 1 {
        if err := r.client.Del(ctx, keys[0]).Err(); err != nil {
            return fmt.Errorf("redis cache delayed del %q: %w", keys[0], err)
        }
        return nil
    }
    _, _, err := r.delChunk(ctx, keys, false)
    if err != nil {
        return fmt.Errorf("redis cache delayed mdel: %w", err)
    }
    return nil
}

func (r *redisCache) resolveOptions(opts ...cache.Opts) (cache.CallOption, error) {
    callOpt := cache.CallOption{
        Timeout:            r.cfg.defaultTimeout,
        RandomTimeout:      r.cfg.defaultRandomTimeout,
        NotFoundTTL:        r.cfg.defaultNotFoundTTL,
        FallbackOnCacheErr: r.cfg.fallbackOnCacheErr,
    }
    for _, o := range opts {
        if o != nil {
            o(&callOpt)
        }
    }

    if callOpt.Timeout < time.Millisecond {
        return cache.CallOption{}, fmt.Errorf("%w: timeout must be >= 1ms", cache.ErrInvalidTTL)
    }
    if callOpt.RandomTimeout < 0 {
        return cache.CallOption{}, fmt.Errorf("%w: random timeout must be >= 0", cache.ErrInvalidTTL)
    }
    if callOpt.NotFoundTTL < 0 || (callOpt.NotFoundTTL > 0 && callOpt.NotFoundTTL < time.Millisecond) {
        return cache.CallOption{}, fmt.Errorf("%w: not-found ttl must be 0 or >= 1ms", cache.ErrInvalidTTL)
    }
    // 未显式指定 WithRandomTimeout 时，默认抖动收敛在基础 TTL 的 20% 以内，避免短缓存被默认 90s 抖动显著拉长。
    if !callOpt.HasRandomTimeout && callOpt.RandomTimeout > 0 {
        callOpt.RandomTimeout = min(callOpt.RandomTimeout, callOpt.Timeout/5)
    }

    return callOpt, nil
}

func (r *redisCache) resolveDelDelay(opts ...cache.DelOpts) (time.Duration, error) {
    var opt cache.DelOption
    if r.delayed != nil {
        opt.Delay = r.cfg.delayedDeleteDelay
    }
    for _, o := range opts {
        if o != nil {
            o(&opt)
        }
    }
    if opt.Delay < 0 || opt.Delay > cache.MaxDelayedDeleteDelay {
        return 0, fmt.Errorf("%w: delay must be in [0, %v]", cache.ErrInvalidDelay, cache.MaxDelayedDeleteDelay)
    }
    if opt.Delay > 0 && r.delayed == nil {
        return 0, cache.ErrDelayedDeleteDisabled
    }
    return opt.Delay, nil
}

func (r *redisCache) isNotFoundPlaceholder(val string) bool {
    return r.cfg.notFoundPlaceholder != "" && val == r.cfg.notFoundPlaceholder
}

func (r *redisCache) reportError(ctx context.Context, err error) {
    if r.cfg.onError != nil && err != nil {
        r.cfg.onError(ctx, err)
    }
}

func isNilClient(client redis.Cmdable) bool {
    if client == nil {
        return true
    }
    v := reflect.ValueOf(client)
    switch v.Kind() {
    case reflect.Ptr, reflect.Interface, reflect.Map, reflect.Slice, reflect.Chan, reflect.Func:
        return v.IsNil()
    default:
        return false
    }
}

func computeTTL(base, jitter time.Duration) time.Duration {
    if jitter <= 0 {
        return base
    }
    extra := time.Duration(randv2.Int64N(int64(jitter)))
    if base > math.MaxInt64-extra {
        return math.MaxInt64
    }
    return base + extra
}

// computeNotFoundTTL 为空值占位符计算过期时间，随机抖动上限收敛在 notFoundTTL/5 以内，
// 避免默认的大抖动时间把短 NotFoundTTL 显著拉长。
func computeNotFoundTTL(notFoundTTL, randomTimeout time.Duration) time.Duration {
    if randomTimeout <= 0 {
        return notFoundTTL
    }
    maxJitter := min(randomTimeout, notFoundTTL/5)
    if maxJitter <= 0 {
        return notFoundTTL
    }
    return computeTTL(notFoundTTL, maxJitter)
}

func validateAndDedupKeys(keys []string) ([]string, error) {
    seen := make(map[string]struct{}, len(keys))
    unique := make([]string, 0, len(keys))
    for i, k := range keys {
        if k == "" {
            return nil, fmt.Errorf("%w at index %d", cache.ErrInvalidKey, i)
        }
        if _, exists := seen[k]; exists {
            continue
        }
        seen[k] = struct{}{}
        unique = append(unique, k)
    }
    return unique, nil
}
