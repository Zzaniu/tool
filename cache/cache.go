// Package cache 提供旧版缓存接口。
//
// Deprecated: 请迁移至 github.com/Zzaniu/tool/cache/v2。
package cache

import (
    "context"
    "time"
)

type (
    // Option 是旧版缓存选项。
    //
    // Deprecated: 请迁移至 github.com/Zzaniu/tool/cache/v2。
    Option struct {
        Timeout       time.Duration
        RandomTimeout time.Duration
    }

    // Opts 是旧版缓存选项函数。
    //
    // Deprecated: 请迁移至 github.com/Zzaniu/tool/cache/v2。
    Opts func(*Option)

    // Cache 是旧版缓存接口。
    //
    // Deprecated: 请迁移至 github.com/Zzaniu/tool/cache/v2。
    Cache interface {
        Get(context.Context, string, func() (string, error), ...Opts) (string, error)
        MGet(context.Context, ...string) ([]interface{}, error)
        Del(context.Context, string) (bool, error)
        MDel(context.Context, ...string) ([]bool, error)
    }
)

// WithTimeout 设置缓存过期时间。
//
// Deprecated: 请迁移至 github.com/Zzaniu/tool/cache/v2。
func WithTimeout(timeout time.Duration) Opts {
    return func(opt *Option) {
        opt.Timeout = timeout
    }
}

// WithRandomTimeout 设置缓存随机过期时间。
//
// Deprecated: 请迁移至 github.com/Zzaniu/tool/cache/v2。
func WithRandomTimeout(randomTimeout time.Duration) Opts {
    return func(opt *Option) {
        opt.RandomTimeout = randomTimeout
    }
}
