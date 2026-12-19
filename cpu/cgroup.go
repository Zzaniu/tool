package cpu

import (
    "bufio"
    "errors"
    "fmt"
    "io"
    "os"
    "path/filepath"
    "strconv"
    "strings"
)

const cgroupRootDir = "/sys/fs/cgroup"

// cgroup 统一封装 Linux cgroup v1 与 cgroup v2 路径与读取能力。
type cgroup struct {
    version   int // 1 or 2
    v2Dir     string
    cgroupSet map[string]string
}

func (c *cgroup) Version() int {
    return c.version
}

// CPUQuotaAndPeriod 返回容器 CPU 配额（quota=-1 表示不限）与周期（微秒）。
func (c *cgroup) CPUQuotaAndPeriod() (int64, uint64, error) {
    if c.version == 2 {
        return c.v2CPUMax()
    }
    quota, err := c.CPUCFSQuotaUs()
    if err != nil {
        return 0, 0, err
    }
    period, err := c.CPUCFSPeriodUs()
    if err != nil {
        return 0, 0, err
    }
    return quota, period, nil
}

// CPUUsageNs 返回容器累计 CPU 使用时间（纳秒）。
func (c *cgroup) CPUUsageNs() (uint64, error) {
    if c.version == 2 {
        return c.v2CPUUsageNs()
    }
    return c.CPUAcctUsage()
}

func (c *cgroup) v2CPUMax() (int64, uint64, error) {
    data, err := readFile(filepath.Join(c.v2Dir, "cpu.max"))
    if err != nil {
        return 0, 0, err
    }
    fields := strings.Fields(data)
    if len(fields) < 2 {
        return 0, 0, fmt.Errorf("invalid cgroup v2 cpu.max: %q", data)
    }
    period, err := parseUint(fields[1])
    if err != nil || period == 0 {
        return 0, 0, fmt.Errorf("invalid cgroup v2 cpu.max period: %q", data)
    }
    if fields[0] == "max" {
        return -1, period, nil
    }
    quota, err := strconv.ParseInt(fields[0], 10, 64)
    if err != nil {
        return 0, 0, fmt.Errorf("invalid cgroup v2 cpu.max quota: %q", data)
    }
    return quota, period, nil
}

func (c *cgroup) v2CPUUsageNs() (uint64, error) {
    lines, err := readLines(filepath.Join(c.v2Dir, "cpu.stat"))
    if err != nil {
        return 0, err
    }
    for _, line := range lines {
        fields := strings.Fields(line)
        if len(fields) >= 2 && fields[0] == "usage_usec" {
            usec, parseErr := parseUint(fields[1])
            if parseErr != nil {
                return 0, parseErr
            }
            return usec * 1000, nil
        }
    }
    return 0, errors.New("cgroup v2 cpu.stat missing usage_usec")
}

// CPUCFSQuotaUs cpu.cfs_quota_us (cgroup v1)
func (c *cgroup) CPUCFSQuotaUs() (int64, error) {
    data, err := readFile(filepath.Join(c.cgroupSet["cpu"], "cpu.cfs_quota_us"))
    if err != nil {
        return 0, err
    }
    return strconv.ParseInt(data, 10, 64)
}

// CPUCFSPeriodUs cpu.cfs_period_us (cgroup v1)
func (c *cgroup) CPUCFSPeriodUs() (uint64, error) {
    data, err := readFile(filepath.Join(c.cgroupSet["cpu"], "cpu.cfs_period_us"))
    if err != nil {
        return 0, err
    }
    return parseUint(data)
}

// CPUAcctUsage cpuacct.usage (cgroup v1)
func (c *cgroup) CPUAcctUsage() (uint64, error) {
    data, err := readFile(filepath.Join(c.cgroupSet["cpuacct"], "cpuacct.usage"))
    if err != nil {
        return 0, err
    }
    return parseUint(data)
}

// CPUAcctUsagePerCPU cpuacct.usage_percpu (cgroup v1)
func (c *cgroup) CPUAcctUsagePerCPU() ([]uint64, error) {
    if c.version == 2 {
        return nil, errors.New("cpuacct.usage_percpu not supported in cgroup v2")
    }
    data, err := readFile(filepath.Join(c.cgroupSet["cpuacct"], "cpuacct.usage_percpu"))
    if err != nil {
        return nil, err
    }
    var usage []uint64
    for _, v := range strings.Fields(data) {
        u, parseErr := parseUint(v)
        if parseErr != nil {
            return nil, parseErr
        }
        if u != 0 {
            usage = append(usage, u)
        }
    }
    return usage, nil
}

// CPUSetCPUs 读取 cpuset.cpus（cgroup v2 优先读取 cpuset.cpus.effective）。
func (c *cgroup) CPUSetCPUs() ([]uint64, error) {
    var data string
    var err error
    if c.version == 2 {
        data, err = readFile(filepath.Join(c.v2Dir, "cpuset.cpus.effective"))
        if err != nil || data == "" {
            data, err = readFile(filepath.Join(c.v2Dir, "cpuset.cpus"))
        }
    } else {
        data, err = readFile(filepath.Join(c.cgroupSet["cpuset"], "cpuset.cpus"))
    }
    if err != nil {
        return nil, err
    }
    cpus, err := ParseUintList(data)
    if err != nil {
        return nil, err
    }
    sets := make([]uint64, 0, len(cpus))
    for k := range cpus {
        sets = append(sets, uint64(k))
    }
    return sets, nil
}

func currentcGroup() (*cgroup, error) {
    pid := os.Getpid()
    procFile := fmt.Sprintf("/proc/%d/cgroup", pid)
    return parseCgroupFromFile(cgroupRootDir, procFile)
}

func parseCgroupFromFile(rootDir, procCgroupFile string) (*cgroup, error) {
    fp, err := os.Open(procCgroupFile)
    if err != nil {
        return nil, err
    }
    defer fp.Close()

    var (
        v2RelPath string
        hasV2     bool
        cgroupSet = make(map[string]string)
    )

    buf := bufio.NewReader(fp)
    for {
        line, readErr := buf.ReadString('\n')
        if readErr != nil && !errors.Is(readErr, io.EOF) {
            return nil, readErr
        }
        trimmed := strings.TrimSpace(line)
        if trimmed != "" {
            col := strings.SplitN(trimmed, ":", 3)
            if len(col) != 3 {
                return nil, fmt.Errorf("invalid cgroup format %q", trimmed)
            }
            if col[0] == "0" && col[1] == "" {
                hasV2 = true
                v2RelPath = strings.TrimPrefix(col[2], "/")
            } else {
                controllers := col[1]
                rel := strings.TrimPrefix(col[2], "/")
                subsystems := strings.Split(controllers, ",")
                var combinedDir string
                if len(subsystems) > 1 {
                    candidate := resolveV1SubsysDir(rootDir, controllers, rel)
                    if dirExists(candidate) {
                        combinedDir = candidate
                    }
                }
                for _, subsys := range subsystems {
                    if subsys == "" {
                        continue
                    }
                    if combinedDir != "" {
                        cgroupSet[subsys] = combinedDir
                    } else {
                        cgroupSet[subsys] = resolveV1SubsysDir(rootDir, subsys, rel)
                    }
                }
            }
        }
        if errors.Is(readErr, io.EOF) {
            break
        }
    }

    // 优先检测 cgroup v2（现代 Docker/K8s 默认）
    if hasV2 {
        candidate := filepath.Join(rootDir, filepath.FromSlash(v2RelPath))
        if fileExists(filepath.Join(candidate, "cpu.stat")) {
            return &cgroup{version: 2, v2Dir: candidate}, nil
        }
        // 容器内 cgroup namespace 常把当前容器目录直接挂载到 /sys/fs/cgroup
        if fileExists(filepath.Join(rootDir, "cpu.stat")) {
            return &cgroup{version: 2, v2Dir: rootDir}, nil
        }
    }

    if len(cgroupSet) > 0 {
        return &cgroup{version: 1, cgroupSet: cgroupSet}, nil
    }
    return nil, errors.New("no supported cgroup hierarchy found")
}

func resolveV1SubsysDir(rootDir, subsys, relPath string) string {
    if relPath != "" {
        nested := filepath.Join(rootDir, subsys, filepath.FromSlash(relPath))
        if dirExists(nested) {
            return nested
        }
    }
    return filepath.Join(rootDir, subsys)
}

func fileExists(p string) bool {
    info, err := os.Stat(p)
    return err == nil && !info.IsDir()
}

func dirExists(p string) bool {
    info, err := os.Stat(p)
    return err == nil && info.IsDir()
}
