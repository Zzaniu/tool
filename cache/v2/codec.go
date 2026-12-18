package cache

import (
    "context"
    "encoding/json"
    "fmt"
)

// Codec 定义泛型值与缓存字符串之间的编解码协议。
type Codec[T any] interface {
    Marshal(T) (string, error)
    Unmarshal(string) (T, error)
}

type jsonCodec[T any] struct{}

// JSONCodec 返回基于标准库 encoding/json 的编解码器。
func JSONCodec[T any]() Codec[T] {
    return jsonCodec[T]{}
}

func (jsonCodec[T]) Marshal(v T) (string, error) {
    b, err := json.Marshal(v)
    if err != nil {
        return "", fmt.Errorf("cache json marshal: %w", err)
    }
    return string(b), nil
}

func (jsonCodec[T]) Unmarshal(raw string) (T, error) {
    var v T
    if err := json.Unmarshal([]byte(raw), &v); err != nil {
        return v, fmt.Errorf("cache json unmarshal: %w", err)
    }
    return v, nil
}

// GetTyped 使用指定编解码器从缓存读取或回源加载强类型值。
// 每次调用独立反序列化，避免并发请求间共享可变结构体/切片引用。
func GetTyped[T any](ctx context.Context, c Cache, key string, codec Codec[T], loader func(context.Context) (T, error), opts ...Opts) (T, error) {
    var zero T
    if c == nil {
        return zero, ErrInvalidClient
    }
    if codec == nil {
        return zero, ErrInvalidCodec
    }
    if loader == nil {
        return zero, ErrInvalidLoader
    }
    raw, err := c.Get(ctx, key, func(loadCtx context.Context) (string, error) {
        val, loadErr := loader(loadCtx)
        if loadErr != nil {
            return "", loadErr
        }
        return codec.Marshal(val)
    }, opts...)
    if err != nil {
        return zero, err
    }
    return codec.Unmarshal(raw)
}

// SetTyped 使用指定编解码器将强类型值写入缓存。
func SetTyped[T any](ctx context.Context, c Cache, key string, value T, codec Codec[T], opts ...Opts) error {
    if c == nil {
        return ErrInvalidClient
    }
    if codec == nil {
        return ErrInvalidCodec
    }
    raw, err := codec.Marshal(value)
    if err != nil {
        return err
    }
    return c.Set(ctx, key, raw, opts...)
}

// GetJSON 使用 JSONCodec 读取或回源加载强类型值。
func GetJSON[T any](ctx context.Context, c Cache, key string, loader func(context.Context) (T, error), opts ...Opts) (T, error) {
    return GetTyped(ctx, c, key, JSONCodec[T](), loader, opts...)
}

// SetJSON 使用 JSONCodec 将强类型值写入缓存。
func SetJSON[T any](ctx context.Context, c Cache, key string, value T, opts ...Opts) error {
    return SetTyped(ctx, c, key, value, JSONCodec[T](), opts...)
}
