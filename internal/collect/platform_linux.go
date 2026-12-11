//go:build linux

package collect

import (
	"bufio"
	"os"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/ziyuan77-gev/server_info/internal/protocol"
)

var ignoredFS = map[string]bool{
	"proc": true, "sysfs": true, "tmpfs": true, "devtmpfs": true, "devpts": true,
	"ramfs": true, "cgroup": true, "cgroup2": true, "pstore": true, "securityfs": true,
	"debugfs": true, "tracefs": true, "autofs": true, "mqueue": true, "hugetlbfs": true,
	"configfs": true, "fusectl": true, "bpf": true, "nsfs": true, "rpc_pipefs": true,
	"binfmt_misc": true, "squashfs": true, "efivarfs": true, "selinuxfs": true,
	"nfsd": true, "fuse.lxcfs": true, "fuse.gvfsd-fuse": true, "overlay2": true,
	"9p": true, "drvfs": true,
}

func readCPUTimes() (cpuTimes, error) {
	f, err := os.Open("/proc/stat")
	if err != nil {
		return cpuTimes{}, err
	}
	defer f.Close()

	var out cpuTimes
	gotTotal := false
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 5 || !strings.HasPrefix(fields[0], "cpu") {
			if gotTotal {
				break
			}
			continue
		}
		idle, total, ok := parseCPULine(fields[1:])
		if !ok {
			continue
		}
		if fields[0] == "cpu" {
			out.idle, out.total = idle, total
			gotTotal = true
			continue
		}
		out.cores = append(out.cores, cpuCore{idle: idle, total: total})
	}
	if !gotTotal {
		return cpuTimes{}, os.ErrInvalid
	}
	return out, nil
}

// parseCPULine parses "user nice system idle iowait irq softirq steal ...".
func parseCPULine(fields []string) (idle, total uint64, ok bool) {
	var vals []uint64
	for _, s := range fields {
		v, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			break
		}
		vals = append(vals, v)
	}
	if len(vals) < 4 {
		return 0, 0, false
	}
	for i, v := range vals {
		if i > 7 {
			break
		}
		total += v
	}
	idle = vals[3]
	if len(vals) > 4 {
		idle += vals[4]
	}
	return idle, total, true
}

func readMeminfo() map[string]uint64 {
	out := map[string]uint64{}
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		key := strings.TrimSuffix(fields[0], ":")
		v, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			continue
		}
		out[key] = v * 1024 // kB -> bytes
	}
	return out
}

func readMemory() (protocol.Memory, error) {
	mi := readMeminfo()
	total := mi["MemTotal"]
	avail, ok := mi["MemAvailable"]
	if !ok {
		avail = mi["MemFree"] + mi["Buffers"] + mi["Cached"]
	}
	if total == 0 {
		return protocol.Memory{}, os.ErrInvalid
	}
	used := uint64(0)
	if total > avail {
		used = total - avail
	}
	return protocol.Memory{
		Total:     total,
		Used:      used,
		Available: avail,
		Cached:    mi["Cached"],
		Buffers:   mi["Buffers"],
	}, nil
}

func readSwap() (protocol.Swap, error) {
	mi := readMeminfo()
	total, free := mi["SwapTotal"], mi["SwapFree"]
	used := uint64(0)
	if total > free {
		used = total - free
	}
	return protocol.Swap{Total: total, Used: used}, nil
}

func readDisks() ([]protocol.Disk, error) {
	f, err := os.Open("/proc/self/mounts")
	if err != nil {
		return nil, err
	}
	defer f.Close()

	type cand struct {
		disk protocol.Disk
	}
	var cands []cand
	seen := map[string]bool{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 3 {
			continue
		}
		dev, mount, fstype := unescapeMount(fields[0]), unescapeMount(fields[1]), fields[2]
		opts := ""
		if len(fields) > 3 {
			opts = fields[3]
		}
		if ignoredFS[fstype] || ignoredFS[strings.ToLower(dev)] {
			continue
		}
		// Skip pseudo/bind mounts: they either have no backing device or are
		// read-only system trees (WSL/container internals) that cannot fill up.
		if dev == "" || dev == "none" {
			continue
		}
		if fstype == "overlay" && mount != "/" {
			continue
		}
		if hasMountOpt(opts, "ro") {
			continue
		}
		if mount != "/" && (strings.HasPrefix(mount, "/proc") || strings.HasPrefix(mount, "/sys") ||
			strings.HasPrefix(mount, "/dev") || strings.HasPrefix(mount, "/run")) {
			continue
		}
		if seen[dev+"|"+mount] {
			continue
		}
		seen[dev+"|"+mount] = true
		if st, err := os.Stat(mount); err != nil || !st.IsDir() {
			continue
		}
		var stat syscall.Statfs_t
		if err := syscall.Statfs(mount, &stat); err != nil {
			continue
		}
		bs := uint64(stat.Bsize)
		total := stat.Blocks * bs
		if total == 0 {
			continue
		}
		free := stat.Bavail * bs
		used := total - stat.Bfree*bs
		cands = append(cands, cand{protocol.Disk{
			Mount:  mount,
			Device: dev,
			FSType: fstype,
			Total:  total,
			Used:   used,
			Free:   free,
		}})
	}
	// Prefer the shortest mount point per device (avoids bind-mount noise),
	// then sort by mount point for a stable UI.
	sort.Slice(cands, func(i, j int) bool { return len(cands[i].disk.Mount) < len(cands[j].disk.Mount) })
	byDev := map[string]bool{}
	disks := make([]protocol.Disk, 0, len(cands))
	for _, c := range cands {
		key := c.disk.Device
		if key == "" || key == "none" {
			key = c.disk.Mount
		}
		if byDev[key] {
			continue
		}
		byDev[key] = true
		disks = append(disks, c.disk)
	}
	sort.Slice(disks, func(i, j int) bool {
		if disks[i].Mount == "/" {
			return true
		}
		if disks[j].Mount == "/" {
			return false
		}
		return disks[i].Mount < disks[j].Mount
	})
	return disks, nil
}

func hasMountOpt(opts, want string) bool {
	for _, o := range strings.Split(opts, ",") {
		if o == want {
			return true
		}
	}
	return false
}

func unescapeMount(s string) string {
	return strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`).Replace(s)
}

func readLoad() *protocol.Load {
	b, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return nil
	}
	fields := strings.Fields(string(b))
	if len(fields) < 3 {
		return nil
	}
	l := &protocol.Load{}
	l.One, _ = strconv.ParseFloat(fields[0], 64)
	l.Five, _ = strconv.ParseFloat(fields[1], 64)
	l.Fifteen, _ = strconv.ParseFloat(fields[2], 64)
	return l
}

func readUptime() uint64 {
	b, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(b))
	if len(fields) == 0 {
		return 0
	}
	v, _ := strconv.ParseFloat(fields[0], 64)
	if v < 0 {
		return 0
	}
	return uint64(v)
}

func readNet() (netCounters, error) {
	f, err := os.Open("/proc/net/dev")
	if err != nil {
		return netCounters{}, err
	}
	defer f.Close()

	var c netCounters
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		idx := strings.IndexByte(line, ':')
		if idx < 0 {
			continue
		}
		name := strings.TrimSpace(line[:idx])
		if name == "lo" || strings.HasPrefix(name, "veth") || strings.HasPrefix(name, "docker") ||
			strings.HasPrefix(name, "br-") || strings.HasPrefix(name, "virbr") {
			continue
		}
		fields := strings.Fields(line[idx+1:])
		if len(fields) < 9 {
			continue
		}
		rx, err1 := strconv.ParseUint(fields[0], 10, 64)
		tx, err2 := strconv.ParseUint(fields[8], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		c.rx += rx
		c.tx += tx
	}
	return c, nil
}

func osInfo() (string, string) {
	name := "Linux"
	if b, err := os.ReadFile("/etc/os-release"); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(line, "PRETTY_NAME=") {
				name = strings.Trim(strings.TrimPrefix(line, "PRETTY_NAME="), `"`)
				break
			}
		}
	}
	kernel := ""
	if b, err := os.ReadFile("/proc/sys/kernel/osrelease"); err == nil {
		kernel = strings.TrimSpace(string(b))
	}
	return name, kernel
}

func cpuModel() string {
	f, err := os.Open("/proc/cpuinfo")
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	var hardware string
	for sc.Scan() {
		line := sc.Text()
		if k, v, ok := strings.Cut(line, ":"); ok {
			key := strings.TrimSpace(k)
			val := strings.TrimSpace(v)
			switch key {
			case "model name", "Model", "cpu model":
				if val != "" {
					return val
				}
			case "Hardware":
				hardware = val
			}
		}
	}
	return hardware
}
