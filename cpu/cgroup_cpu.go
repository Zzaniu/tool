package cpu

import (
    "bufio"
    "errors"
    "os"
    "runtime"
    "strconv"
    "strings"
    "sync"

    pscpu "github.com/shirou/gopsutil/v3/cpu"
)

type (
    cgroupCPU struct {
        mu        sync.Mutex
        cg        *cgroup
        sysUsage  func() (uint64, error)
        frequency uint64
        quota     float64
        cores     uint64

        preSystem uint64
        preTotal  uint64
    }
    Info struct {
        Frequency uint64
        Quota     float64
    }
)

func newCgroupCPU() (*cgroupCPU, error) {
    cg, err := currentcGroup()
    if err != nil {
        return nil, err
    }
    cores, err := resolveCPUCores(cg, pscpu.Counts)
    if err != nil {
        return nil, err
    }
    return newCgroupCPUWithDeps(cg, cores, systemCPUUsage, cpuMaxFreq())
}

func resolveCPUCores(cg *cgroup, countFn func(bool) (int, error)) (uint64, error) {
    if countFn != nil {
        if cores, err := countFn(true); err == nil && cores > 0 {
            return uint64(cores), nil
        }
    }
    if cg != nil && cg.Version() == 1 {
        if cpus, err := cg.CPUAcctUsagePerCPU(); err == nil && len(cpus) > 0 {
            return uint64(len(cpus)), nil
        }
    }
    if cg != nil {
        if sets, err := cg.CPUSetCPUs(); err == nil && len(sets) > 0 {
            return uint64(len(sets)), nil
        }
    }
    if cores := runtime.NumCPU(); cores > 0 {
        return uint64(cores), nil
    }
    return 0, errors.New("unable to determine CPU core count")
}

func newCgroupCPUWithDeps(cg *cgroup, cores uint64, sysUsage func() (uint64, error), maxFreq uint64) (*cgroupCPU, error) {
    if cg == nil || cores == 0 || sysUsage == nil {
        return nil, errors.New("invalid cgroup CPU configuration")
    }

    quota := float64(cores)
    if sets, err := cg.CPUSetCPUs(); err == nil && len(sets) > 0 {
        quota = float64(len(sets))
    }

    if cq, period, err := cg.CPUQuotaAndPeriod(); err == nil && cq > 0 && period > 0 {
        limit := float64(cq) / float64(period)
        if limit > 0 && limit < quota {
            quota = limit
        }
    }
    if quota <= 0 {
        quota = float64(cores)
    }

    preSystem, err := sysUsage()
    if err != nil {
        return nil, err
    }
    preTotal, err := cg.CPUUsageNs()
    if err != nil {
        return nil, err
    }

    return &cgroupCPU{
        cg:        cg,
        sysUsage:  sysUsage,
        frequency: maxFreq,
        quota:     quota,
        cores:     cores,
        preSystem: preSystem,
        preTotal:  preTotal,
    }, nil
}

func (cpu *cgroupCPU) Usage() (u uint32, err error) {
    cpu.mu.Lock()
    defer cpu.mu.Unlock()

    total, err := cpu.cg.CPUUsageNs()
    if err != nil {
        return 0, err
    }
    system, err := cpu.sysUsage()
    if err != nil {
        return 0, err
    }

    if system > cpu.preSystem && total >= cpu.preTotal && cpu.quota > 0 {
        deltaTotal := total - cpu.preTotal
        deltaSystem := system - cpu.preSystem
        ratio := (float64(deltaTotal) * float64(cpu.cores) * 1e3) / (float64(deltaSystem) * cpu.quota)
        if ratio > 0 {
            u = uint32(ratio)
        }
    }
    cpu.preSystem = system
    cpu.preTotal = total
    return u, nil
}

func (cpu *cgroupCPU) Info() Info {
    return Info{
        Frequency: cpu.frequency,
        Quota:     cpu.quota,
    }
}

const nanoSecondsPerSecond = 1e9

// ErrNoCFSLimit is no quota limit
var ErrNoCFSLimit = errors.New("no quota limit")

var clockTicksPerSecond = uint64(getClockTicks())

// systemCPUUsage returns the host system's cpu usage in nanoseconds.
func systemCPUUsage() (usage uint64, err error) {
    var (
        line string
        f    *os.File
    )
    if f, err = os.Open("/proc/stat"); err != nil {
        return
    }
    bufReader := bufio.NewReaderSize(f, 128)
    defer f.Close()
    for err == nil {
        if line, err = bufReader.ReadString('\n'); err != nil {
            return
        }
        parts := strings.Fields(line)
        if len(parts) == 0 {
            continue
        }
        switch parts[0] {
        case "cpu":
            if len(parts) < 8 {
                err = errors.New("bad format of cpu stats")
                return
            }
            var totalClockTicks uint64
            for _, i := range parts[1:8] {
                var v uint64
                if v, err = strconv.ParseUint(i, 10, 64); err != nil {
                    return
                }
                totalClockTicks += v
            }
            usage = (totalClockTicks * nanoSecondsPerSecond) / clockTicksPerSecond
            return
        }
    }
    err = errors.New("bad stats format")
    return
}

func cpuFreq() uint64 {
    lines, err := readLines("/proc/cpuinfo")
    if err != nil {
        return 0
    }
    for _, line := range lines {
        fields := strings.Split(line, ":")
        if len(fields) < 2 {
            continue
        }
        key := strings.TrimSpace(fields[0])
        value := strings.TrimSpace(fields[1])
        if key == "cpu MHz" || key == "clock" {
            if t, err := strconv.ParseFloat(strings.Replace(value, "MHz", "", 1), 64); err == nil {
                return uint64(t * 1000.0 * 1000.0)
            }
        }
    }
    return 0
}

func cpuMaxFreq() uint64 {
    feq := cpuFreq()
    data, err := readFile("/sys/devices/system/cpu/cpu0/cpufreq/cpuinfo_max_freq")
    if err != nil {
        return feq
    }
    cfeq, err := parseUint(data)
    if err == nil {
        feq = cfeq
    }
    return feq
}

func getClockTicks() int {
    return 100
}
