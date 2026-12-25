package cache

import (
    "context"
    "errors"
    "time"
)

// MaxDelayedDeleteDelay 是延迟双删允许的最大延迟时长（通用防误用上限）。
const MaxDelayedDeleteDelay = 30 * time.Second

var (
    // ErrNotFound 表示数据源中不存在目标记录，可用于配合 NotFoundTTL 防止缓存穿透。
    ErrNotFound = errors.New("cache: not found")
    // ErrInvalidClient 表示缓存客户端为空（包含 typed-nil 接口）。
    ErrInvalidClient = errors.New("cache: nil client")
    // ErrInvalidContext 表示传入的 context 为 nil。
    ErrInvalidContext = errors.New("cache: nil context")
    // ErrInvalidKey 表示 key 为空字符串。
    ErrInvalidKey = errors.New("cache: empty key")
    // ErrInvalidLoader 表示回源函数 loader 为 nil。
    ErrInvalidLoader = errors.New("cache: nil loader")
    // ErrInvalidTTL 表示过期时间、随机抖动或空值缓存时长配置不合法。
    ErrInvalidTTL = errors.New("cache: invalid ttl")
    // ErrInvalidDelay 表示单次删除传入的延迟双删时长不合法（小于 0 或超过 MaxDelayedDeleteDelay）。
    ErrInvalidDelay = errors.New("cache: invalid delete delay")
    // ErrDelayedDeleteDisabled 表示缓存实例未开启延迟双删，但单次删除传入了大于 0 的延迟时长。
    ErrDelayedDeleteDisabled = errors.New("cache: delayed double delete is disabled")
    // ErrInvalidCodec 表示编解码器为 nil。
    ErrInvalidCodec = errors.New("cache: nil codec")
    // ErrPlaceholderConflict 表示业务写入值与 NotFound 占位符冲突。
    ErrPlaceholderConflict = errors.New("cache: value conflicts with not-found placeholder")
    // ErrDelayedQueueFull 表示异步延迟双删队列已满，部分二次删除任务被丢弃。
    ErrDelayedQueueFull = errors.New("cache: delayed delete queue is full")
    // ErrClosed 表示缓存实例已关闭，不再接受新的读写删请求。
    ErrClosed = errors.New("cache: instance is closed")
)

// ItemStatus 描述 MGet 中单个 key 的查询状态。
type ItemStatus uint8

const (
    StatusMiss ItemStatus = iota
    StatusHit
    StatusNotFound
)

// Item 表示 MGet 中单个 key 的查询结果。
type Item struct {
    Value  string
    Status ItemStatus
}

// Hit 返回该 key 是否命中有效业务缓存值。
func (i Item) Hit() bool {
    return i.Status == StatusHit
}

// Miss 返回该 key 是否未命中缓存。
func (i Item) Miss() bool {
    return i.Status == StatusMiss
}

// NotFound 返回该 key 是否命中 NotFound 空占位符。
func (i Item) NotFound() bool {
    return i.Status == StatusNotFound
}

type (
    // Loader 在缓存未命中时用于从数据源加载数据。
    Loader func(ctx context.Context) (string, error)

    // CallOption 描述单次 Get/Set 调用可覆盖的参数。
    CallOption struct {
        Timeout            time.Duration
        RandomTimeout      time.Duration
        HasRandomTimeout   bool
        NotFoundTTL        time.Duration
        FallbackOnCacheErr bool
    }

    // Opts 修改单次 Get/Set 的调用选项。
    Opts func(*CallOption)

    // DelOption 描述单次 Del/MDel 调用可覆盖的参数。
    DelOption struct {
        Delay time.Duration
    }

    // DelOpts 修改单次 Del/MDel 的调用选项。
    DelOpts func(*DelOption)

    // Cache 定义基于字符串的缓存抽象。
    Cache interface {
        // Get 优先读缓存，未命中时合并同 key 并发回源并回写缓存。
        // 并发合并回源时，写回选项（Timeout/RandomTimeout/NotFoundTTL）以首个触发回源的调用为准；
        // 回源写回仅在 key 不存在时生效（SetNX），不覆盖并发 Set 写入的新值。
        Get(ctx context.Context, key string, loader Loader, opts ...Opts) (string, error)

        // Set 主动覆盖写入缓存。
        Set(ctx context.Context, key string, value string, opts ...Opts) error

        // MGet 批量读取缓存并区分命中、未命中与 NotFound 空占位。
        // 作为只读操作，任一 key 或批次出错时返回 (nil, err)，避免调用方误用残缺结果。
        MGet(ctx context.Context, keys ...string) (map[string]Item, error)

        // Del 删除单个缓存 key，返回删除前该 key 是否存在。
        Del(ctx context.Context, key string, opts ...DelOpts) (bool, error)

        // MDel 批量删除缓存 key，返回实际删除的 key 数量。
        // 由于删除具有不可逆副作用，中途出错时返回已删除的部分数量及错误。
        MDel(ctx context.Context, keys []string, opts ...DelOpts) (int64, error)

        // Close 关闭缓存实例并排空后台异步任务（如延迟双删队列），但不关闭外部传入的底层客户端。
        // 关闭后调用 Get/Set/MGet/Del/MDel 将统一返回 ErrClosed。
        Close(ctx context.Context) error
    }
)

// WithTimeout 覆盖本次调用的基础过期时间（必须 >= 1ms）。
func WithTimeout(timeout time.Duration) Opts {
    return func(opt *CallOption) {
        opt.Timeout = timeout
    }
}

// WithRandomTimeout 覆盖本次调用的随机抖动上限，实际附加时长在 [0, randomTimeout) 内随机取值；
// 传入 0 表示不附加随机抖动。
func WithRandomTimeout(randomTimeout time.Duration) Opts {
    return func(opt *CallOption) {
        opt.RandomTimeout = randomTimeout
        opt.HasRandomTimeout = true
    }
}

// WithNotFoundTTL 覆盖本次 Get 的空值防穿透过期时间；传入 0 表示关闭空值缓存。
func WithNotFoundTTL(ttl time.Duration) Opts {
    return func(opt *CallOption) {
        opt.NotFoundTTL = ttl
    }
}

// WithFallbackOnCacheError 覆盖本次 Get 读缓存失败时是否降级回源。
func WithFallbackOnCacheError(enable bool) Opts {
    return func(opt *CallOption) {
        opt.FallbackOnCacheErr = enable
    }
}

// WithDeleteDelay 覆盖本次删除的延迟双删等待时长：
// (0, MaxDelayedDeleteDelay] 表示按指定时长执行延迟双删（需实例已开启延迟双删）；
// 0 表示本次跳过延迟双删（不取消堆中已有的旧任务）；
// < 0 或 > MaxDelayedDeleteDelay 将返回 ErrInvalidDelay。
func WithDeleteDelay(delay time.Duration) DelOpts {
    return func(opt *DelOption) {
        opt.Delay = delay
    }
}
