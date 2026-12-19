package cpu

import (
    "errors"
    "os"
    "path/filepath"
    "sync"
    "sync/atomic"
    "testing"
    "time"
)

func TestCgroupV2ParsingAndUsage(t *testing.T) {
    root := t.TempDir()
    cgDir := filepath.Join(root, "kubepods", "pod1")
    if err := os.MkdirAll(cgDir, 0o755); err != nil {
        t.Fatal(err)
    }
    procFile := filepath.Join(root, "proc_cgroup")
    if err := os.WriteFile(procFile, []byte("0::/kubepods/pod1\n"), 0o644); err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile(filepath.Join(cgDir, "cpu.max"), []byte("200000 100000\n"), 0o644); err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile(filepath.Join(cgDir, "cpuset.cpus.effective"), []byte("0-3\n"), 0o644); err != nil {
        t.Fatal(err)
    }
    statPath := filepath.Join(cgDir, "cpu.stat")
    if err := os.WriteFile(statPath, []byte("usage_usec 1000000\nuser_usec 600000\n"), 0o644); err != nil {
        t.Fatal(err)
    }

    cg, err := parseCgroupFromFile(root, procFile)
    if err != nil {
        t.Fatalf("parseCgroupFromFile v2 failed: %v", err)
    }
    if cg.Version() != 2 {
        t.Fatalf("version = %d, want 2", cg.Version())
    }

    var sysNs atomic.Uint64
    sysNs.Store(10_000_000_000) // 10s
    cc, err := newCgroupCPUWithDeps(cg, 4, func() (uint64, error) {
        return sysNs.Load(), nil
    }, 2400000)
    if err != nil {
        t.Fatalf("newCgroupCPUWithDeps failed: %v", err)
    }
    if cc.Info().Quota != 2.0 {
        t.Fatalf("quota = %v, want 2.0", cc.Info().Quota)
    }

    // Advance container usage by +500_000 usec (0.5s) and system usage across 4 cores by +2s (0.5s wall * 4 cores).
    // On quota=2 cores over 0.5s wall, max capacity is 1.0s CPU time -> 0.5s / 1.0s = 50% -> 500 permille.
    if err := os.WriteFile(statPath, []byte("usage_usec 1500000\n"), 0o644); err != nil {
        t.Fatal(err)
    }
    sysNs.Store(12_000_000_000)

    u, err := cc.Usage()
    if err != nil {
        t.Fatalf("Usage() err = %v", err)
    }
    if u != 500 {
        t.Fatalf("Usage() = %d, want 500", u)
    }

    // No increase in container usage -> Usage() must drop cleanly to 0 (no underflow)
    sysNs.Store(14_000_000_000)
    u, err = cc.Usage()
    if err != nil || u != 0 {
        t.Fatalf("idle Usage() = %d, %v; want 0, nil", u, err)
    }

    // Counter rollback must not underflow uint64
    if err := os.WriteFile(statPath, []byte("usage_usec 100\n"), 0o644); err != nil {
        t.Fatal(err)
    }
    sysNs.Store(16_000_000_000)
    u, err = cc.Usage()
    if err != nil || u != 0 {
        t.Fatalf("rollback Usage() = %d, %v; want 0, nil", u, err)
    }
}

func TestCgroupV1ParsingAndUsage(t *testing.T) {
    root := t.TempDir()
    for _, sub := range []string{"cpu", "cpuacct", "cpuset"} {
        if err := os.MkdirAll(filepath.Join(root, sub), 0o755); err != nil {
            t.Fatal(err)
        }
    }
    procFile := filepath.Join(root, "proc_cgroup_v1")
    content := "4:cpu,cpuacct:/docker/abc\n5:cpuset:/docker/abc\n"
    if err := os.WriteFile(procFile, []byte(content), 0o644); err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile(filepath.Join(root, "cpu", "cpu.cfs_quota_us"), []byte("100000\n"), 0o644); err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile(filepath.Join(root, "cpu", "cpu.cfs_period_us"), []byte("100000\n"), 0o644); err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile(filepath.Join(root, "cpuset", "cpuset.cpus"), []byte("0-1\n"), 0o644); err != nil {
        t.Fatal(err)
    }
    acctPath := filepath.Join(root, "cpuacct", "cpuacct.usage")
    if err := os.WriteFile(acctPath, []byte("1000000000\n"), 0o644); err != nil {
        t.Fatal(err)
    }

    cg, err := parseCgroupFromFile(root, procFile)
    if err != nil {
        t.Fatalf("parseCgroupFromFile v1 failed: %v", err)
    }
    if cg.Version() != 1 {
        t.Fatalf("version = %d, want 1", cg.Version())
    }

    var sysNs atomic.Uint64
    sysNs.Store(10_000_000_000)
    cc, err := newCgroupCPUWithDeps(cg, 2, func() (uint64, error) {
        return sysNs.Load(), nil
    }, 0)
    if err != nil {
        t.Fatalf("newCgroupCPUWithDeps v1 failed: %v", err)
    }
    if cc.Info().Quota != 1.0 {
        t.Fatalf("v1 quota = %v, want 1.0", cc.Info().Quota)
    }

    if err := os.WriteFile(acctPath, []byte("1500000000\n"), 0o644); err != nil {
        t.Fatal(err)
    }
    sysNs.Store(12_000_000_000)
    u, err := cc.Usage()
    if err != nil || u != 500 {
        t.Fatalf("v1 Usage() = %d, %v; want 500, nil", u, err)
    }
}

func TestCgroupV1CombinedMount(t *testing.T) {
    root := t.TempDir()
    // Only combined cpu,cpuacct directory exists (no standalone cpu/ or cpuacct/ dir)
    combinedDir := filepath.Join(root, "cpu,cpuacct")
    cpusetDir := filepath.Join(root, "cpuset")
    for _, d := range []string{combinedDir, cpusetDir} {
        if err := os.MkdirAll(d, 0o755); err != nil {
            t.Fatal(err)
        }
    }
    procFile := filepath.Join(root, "proc_cgroup_combined")
    content := "4:cpu,cpuacct:/docker/pod1\n5:cpuset:/docker/pod1\n"
    if err := os.WriteFile(procFile, []byte(content), 0o644); err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile(filepath.Join(combinedDir, "cpu.cfs_quota_us"), []byte("150000\n"), 0o644); err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile(filepath.Join(combinedDir, "cpu.cfs_period_us"), []byte("100000\n"), 0o644); err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile(filepath.Join(cpusetDir, "cpuset.cpus"), []byte("0-3\n"), 0o644); err != nil {
        t.Fatal(err)
    }
    acctPath := filepath.Join(combinedDir, "cpuacct.usage")
    if err := os.WriteFile(acctPath, []byte("2000000000\n"), 0o644); err != nil {
        t.Fatal(err)
    }

    cg, err := parseCgroupFromFile(root, procFile)
    if err != nil {
        t.Fatalf("parseCgroupFromFile combined failed: %v", err)
    }
    if _, hasCombinedKey := cg.cgroupSet["cpu,cpuacct"]; hasCombinedKey {
        t.Fatal("unused combined key cpu,cpuacct should not be stored in cgroupSet")
    }
    if cg.cgroupSet["cpu"] != combinedDir || cg.cgroupSet["cpuacct"] != combinedDir {
        t.Fatalf("unexpected v1 dirs: %+v", cg.cgroupSet)
    }

    var sysNs atomic.Uint64
    sysNs.Store(10_000_000_000)
    cc, err := newCgroupCPUWithDeps(cg, 4, func() (uint64, error) {
        return sysNs.Load(), nil
    }, 0)
    if err != nil {
        t.Fatalf("newCgroupCPUWithDeps combined failed: %v", err)
    }
    if cc.Info().Quota != 1.5 {
        t.Fatalf("combined v1 quota = %v, want 1.5", cc.Info().Quota)
    }
}

func TestCgroupV2CoresFallback(t *testing.T) {
    root := t.TempDir()
    if err := os.WriteFile(filepath.Join(root, "cpu.stat"), []byte("usage_usec 100\n"), 0o644); err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile(filepath.Join(root, "cpuset.cpus.effective"), []byte("0-2\n"), 0o644); err != nil {
        t.Fatal(err)
    }
    cg := &cgroup{version: 2, v2Dir: root}

    cores, err := resolveCPUCores(cg, func(bool) (int, error) {
        return 0, errors.New("psutil failed")
    })
    if err != nil || cores != 3 {
        t.Fatalf("v2 fallback cores = %d, %v; want 3, nil", cores, err)
    }
}

type fakeCPU struct {
    mu   sync.Mutex
    vals []uint32
    idx  int
}

func (f *fakeCPU) Usage() (uint32, error) {
    f.mu.Lock()
    defer f.mu.Unlock()
    if len(f.vals) == 0 {
        return 0, nil
    }
    v := f.vals[f.idx]
    if f.idx < len(f.vals)-1 {
        f.idx++
    }
    return v, nil
}

func TestMonitorUpdatesZeroAndClosesCleanly(t *testing.T) {
    fc := &fakeCPU{vals: []uint32{420, 0}}
    m := newMonitorWithCPU(fc, 15*time.Millisecond)
    defer m.Close()

    // Wait for async first sample to observe non-zero, then refresh to 0
    sawNonZero := false
    deadline := time.Now().Add(time.Second)
    for time.Now().Before(deadline) {
        u := m.Usage()
        if u == 420 {
            sawNonZero = true
        }
        if sawNonZero && u == 0 {
            break
        }
        time.Sleep(5 * time.Millisecond)
    }
    if !sawNonZero {
        t.Fatal("expected Monitor to sample initial 420")
    }
    if got := m.Usage(); got != 0 {
        t.Fatalf("Usage() did not refresh to 0, got %d", got)
    }

    // Idempotent Close
    m.Close()
    m.Close()
}

type slowFakeCPU struct {
    delay time.Duration
    val   uint32
}

func (s *slowFakeCPU) Usage() (uint32, error) {
    time.Sleep(s.delay)
    return s.val, nil
}

func TestMonitorZeroValueCloseAndNonBlockingStart(t *testing.T) {
    // Zero-value Monitor.Close must not panic
    var zero Monitor
    zero.Close()

    // Constructor must not block waiting for slow Usage() sample
    start := time.Now()
    m := newMonitorWithCPU(&slowFakeCPU{delay: 120 * time.Millisecond, val: 250}, 200*time.Millisecond)
    if elapsed := time.Since(start); elapsed > 50*time.Millisecond {
        m.Close()
        t.Fatalf("newMonitorWithCPU blocked for %v, expected immediate return", elapsed)
    }
    m.Close()
}

func TestUtilsEdgeCases(t *testing.T) {
    // readLinesOffsetN preserves last line without trailing newline
    p := filepath.Join(t.TempDir(), "no_trailing_nl.txt")
    if err := os.WriteFile(p, []byte("line1\nline2\nlastline"), 0o644); err != nil {
        t.Fatal(err)
    }
    lines, err := readLines(p)
    if err != nil {
        t.Fatalf("readLines err = %v", err)
    }
    if len(lines) != 3 || lines[2] != "lastline" {
        t.Fatalf("readLines = %q, want 3 lines ending with lastline", lines)
    }

    // ParseUintList
    m, err := ParseUintList("0, 2-4, 7")
    if err != nil || len(m) != 5 || !m[0] || !m[2] || !m[3] || !m[4] || !m[7] {
        t.Fatalf("ParseUintList = %v, %v", m, err)
    }
    if _, err := ParseUintList("5-2"); err == nil {
        t.Fatal("expected error for reversed range 5-2")
    }
    if _, err := ParseUintList("-1"); err == nil {
        t.Fatal("expected error for negative cpu index")
    }
}
