/*
Author ：zaniu(zzaniu@126.com)
Time   ：2022/11/15 19:35
Desc   :

    ......................我佛慈悲......................

                           _oo0oo_
                          o8888888o
                          88" . "88
                          (| -_- |)
                          0\  =  /0
                        ___/`---'\___
                      .' \\|     |// '.
                     / \\|||  :  |||// \
                    / _||||| -卍-|||||- \
                   |   | \\\  -  /// |   |
                   | \_|  ''\---/''  |_/ |
                   \  .-\__  '-'  ___/-. /
                 ___'. .'  /--.--\  `. .'___
              ."" '<  `.___\_<|>_/___.' >' "".
             | | :  `- \`.;`\ _ /`;.`/ - ` : | |
             \  \ `_.   \_ __\ /__ _/   .-` /  /
         =====`-.____`.___ \_____/___.-`___.-'=====
                           `=---='

    ..................佛祖保佑, 永无BUG...................

*/

// Package safe_goroutine 提供旧版并发任务执行器。
//
// Deprecated: 请迁移至 github.com/Zzaniu/tool/safe-goroutine/v2。
package safe_goroutine

import (
    "context"
    "fmt"
    "runtime/debug"
    "sync"
)

type (
    // SafeGoroutine 是旧版并发任务执行器接口。
    //
    // Deprecated: 请迁移至 github.com/Zzaniu/tool/safe-goroutine/v2。
    SafeGoroutine interface {
        Add(...func() error) // 添加任务
        Do()                 // 异步执行任务
        Wait() error         // 等待任务执行结果, 发生错误时取消未完成任务并返回首个错误
        DoAndWait() error
    }
    safeGoroutine struct {
        mu           sync.Mutex
        wg           sync.WaitGroup
        task         []task
        ctx          context.Context
        cancelFunc   context.CancelFunc
        goroutineNum int
        errOnce      sync.Once
        err          error
        flg          int8
    }
    task struct {
        fn func() error
        ch chan error
    }
)

const (
    defaultGoroutineNum = 10
    maxGoroutineNum     = 500
)

const (
    isAdd = 1 << iota
    isRan
    isDone
)

var (
    onceErr   = fmt.Errorf("SafeGoroutine 不允许重复使用")
    noTaskErr = fmt.Errorf("无任何任务需要执行")
    noRunErr  = fmt.Errorf("请调用 SafeGoroutine.Do() 执行任务")
)

func (t *task) Done(ctx context.Context) <-chan error {
    go func() {
        var err error
        defer func() {
            if e := recover(); e != nil {
                err = fmt.Errorf("panic: %v\n%s", e, debug.Stack())
            }
            t.ch <- err
            close(t.ch)
        }()
        if ctx.Err() != nil {
            err = ctx.Err()
            return
        }
        if t.fn == nil {
            return
        }
        err = t.fn()
    }()
    return t.ch
}

func (s *safeGoroutine) recordErr(err error) {
    if err == nil {
        return
    }
    s.errOnce.Do(func() {
        s.err = err
        s.cancelFunc()
    })
}

func (s *safeGoroutine) Add(fn ...func() error) {
    s.mu.Lock()
    defer s.mu.Unlock()
    if s.flg&isRan == isRan {
        panic(onceErr)
    }
    s.flg |= isAdd
    if s.task == nil {
        s.task = make([]task, 0, len(fn))
    }
    for _, v := range fn {
        s.task = append(s.task, task{fn: v, ch: make(chan error, 1)})
    }
}

// Do 执行任务
func (s *safeGoroutine) Do() {
    s.mu.Lock()
    if s.flg&isAdd != isAdd {
        s.mu.Unlock()
        panic(noTaskErr)
    }
    if s.flg&isRan == isRan {
        s.mu.Unlock()
        panic(onceErr)
    }
    s.flg |= isRan
    tasks := s.task
    limit := s.goroutineNum
    usePool := len(tasks) > limit
    // 在公布 isRan 状态前完成 WaitGroup 计数注册，避免并发调用 Wait() 时看到计数 0 提前返回。
    if len(tasks) > 0 {
        if !usePool {
            s.wg.Add(len(tasks))
        } else {
            s.wg.Add(1 + limit)
        }
    }
    s.mu.Unlock()

    if len(tasks) == 0 {
        return
    }
    if !usePool {
        s.do(tasks)
    } else {
        s.do2(tasks, limit)
    }
}

func (s *safeGoroutine) runTask(t task) error {
    if err := s.ctx.Err(); err != nil {
        return err
    }
    doneCh := t.Done(s.ctx)
    select {
    case <-s.ctx.Done():
        return s.ctx.Err()
    case err := <-doneCh:
        return err
    }
}

func (s *safeGoroutine) do(tasks []task) {
    for _, t := range tasks {
        go func(t task) {
            defer s.wg.Done()
            if err := s.runTask(t); err != nil {
                s.recordErr(err)
            }
        }(t)
    }
}

func (s *safeGoroutine) do2(tasks []task, limit int) {
    taskCh := make(chan task)
    go func() { // 发送任务
        defer s.wg.Done()
        defer close(taskCh)
        for _, v := range tasks {
            select {
            case <-s.ctx.Done():
                s.recordErr(s.ctx.Err())
                return
            case taskCh <- v:
            }
        }
    }()

    for i := 0; i < limit; i++ {
        go func() {
            defer s.wg.Done()
            for {
                if err := s.ctx.Err(); err != nil {
                    s.recordErr(err)
                    return
                }
                select {
                case <-s.ctx.Done():
                    s.recordErr(s.ctx.Err())
                    return
                case t, ok := <-taskCh:
                    if !ok {
                        return
                    }
                    if err := s.runTask(t); err != nil {
                        s.recordErr(err)
                        return
                    }
                }
            }
        }()
    }
}

func (s *safeGoroutine) Wait() error {
    s.mu.Lock()
    if s.flg&isRan != isRan {
        s.mu.Unlock()
        panic(noRunErr)
    }
    if s.flg&isDone == isDone {
        s.mu.Unlock()
        panic(onceErr)
    }
    s.flg |= isDone
    s.mu.Unlock()

    s.wg.Wait()
    s.cancelFunc()
    return s.err
}

func (s *safeGoroutine) DoAndWait() error {
    s.Do()
    return s.Wait()
}

// NewSafeGoroutine new 一个最大 10 个 task 并发执行的 SafeGoroutine。
//
// Deprecated: 请迁移至 github.com/Zzaniu/tool/safe-goroutine/v2。
func NewSafeGoroutine(ctx context.Context) SafeGoroutine {
    return NewSafeGoroutineWithTaskNum(ctx, defaultGoroutineNum)
}

// NewSafeGoroutineWithTaskNum new 一个最大 taskNum 个 task 并发执行的 SafeGoroutine。
//
// Deprecated: 请迁移至 github.com/Zzaniu/tool/safe-goroutine/v2。
func NewSafeGoroutineWithTaskNum(ctx context.Context, taskNum int) SafeGoroutine {
    if ctx == nil {
        ctx = context.Background()
    }
    if taskNum <= 0 {
        taskNum = defaultGoroutineNum
    } else if taskNum > maxGoroutineNum {
        taskNum = maxGoroutineNum
    }
    cancelCtx, cancelFunc := context.WithCancel(ctx)
    return &safeGoroutine{ctx: cancelCtx, cancelFunc: cancelFunc, goroutineNum: taskNum}
}
