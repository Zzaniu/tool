package sre

import (
    "errors"
    "math"
    randv2 "math/rand/v2"

    "github.com/Zzaniu/tool/window"
)

const defaultK = 1 / 0.8

var ErrNotAllowed = errors.New("circuitbreaker: not allowed for circuit open")

// SreBreaker google sre 弹性熔断器
type (
    SreBreaker struct {
        k       float64
        policy  window.Rolling
        request uint64 // 如果请求总数小于这个数的话, 不开启熔断
    }
    Opt struct {
        k       float64
        request uint64
        opts    []window.Option
    }

    Option func(*Opt)
)

// Allow 是否允许该请求通过, 如果返回 error 说明被熔断了
func (s *SreBreaker) Allow() error {
    accept, reqTotal := s.policy.Summary()
    requests := s.k * float64(accept)
    if reqTotal < s.request || float64(reqTotal) < requests {
        return nil
    }
    dr := math.Max(0, (float64(reqTotal)-requests)/float64(reqTotal+1))
    if dr <= 0 {
        return nil
    }
    if s.trueOnProba(dr) {
        return ErrNotAllowed
    }
    return nil
}

// MarkSuccess 标记成功
func (s *SreBreaker) MarkSuccess() {
    s.policy.Add(1)
}

// MarkFailed 标记失败
func (s *SreBreaker) MarkFailed() {
    s.policy.Add(0)
}

func (s *SreBreaker) trueOnProba(proba float64) bool {
    return randv2.Float64() < proba
}

func WithK(k float64) Option {
    return func(opt *Opt) {
        opt.k = k
    }
}

func WithRequest(request uint64) Option {
    return func(opt *Opt) {
        opt.request = request
    }
}

func WithPolicyOption(policy ...window.Option) Option {
    return func(opt *Opt) {
        opt.opts = append(opt.opts, policy...)
    }
}

func NewSreBreaker(opts ...Option) *SreBreaker {
    opt := Opt{
        k:       defaultK,
        request: 5,
    }

    for _, o := range opts {
        if o != nil {
            o(&opt)
        }
    }
    if opt.k <= 0 || math.IsNaN(opt.k) || math.IsInf(opt.k, 0) {
        opt.k = defaultK
    }

    return &SreBreaker{
        k:       opt.k, // 默认 10 个里面允许 2 个异常
        request: opt.request,
        policy:  window.NewRollingPolicy(opt.opts...),
    }
}
