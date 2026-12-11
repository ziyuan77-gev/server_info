// Package collect gathers host metrics without any third-party dependency.
// Platform specific probing lives in platform_*.go files.
package collect

import (
	"math"
	"os"
	"runtime"
	"sync"
	"time"

	"github.com/ziyuan77-gev/server_info/internal/protocol"
)

type cpuCore struct{ idle, total uint64 }

type cpuTimes struct {
	idle  uint64
	total uint64
	cores []cpuCore
}

type netCounters struct{ rx, tx uint64 }

// Collector keeps the previous sample so CPU and network rates are deltas.
type Collector struct {
	mu      sync.Mutex
	prevCPU cpuTimes
	prevNet netCounters
	prevAt  time.Time
}

// New creates a collector primed with a baseline sample.
func New() *Collector {
	c := &Collector{}
	c.prevCPU, _ = readCPUTimes()
	c.prevNet, _ = readNet()
	c.prevAt = time.Now()
	return c
}

// Collect returns a fresh snapshot. NodeID and Agent are filled by the caller.
func (c *Collector) Collect() protocol.Report {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := time.Now()
	rep := protocol.Report{
		Hostname: hostname(),
		OS:       runtime.GOOS,
		Arch:     runtime.GOARCH,
		Uptime:   readUptime(),
		AgentTS:  now.UTC(),
	}
	rep.OSName, rep.Kernel = osInfo()
	rep.CPU.Cores = runtime.NumCPU()
	rep.CPU.Model = cpuModel()
	rep.Load = readLoad()

	// CPU usage is the delta since the previous sample.
	if cur, err := readCPUTimes(); err == nil {
		if c.prevCPU.total > 0 && cur.total > c.prevCPU.total {
			busy := (cur.total - c.prevCPU.total) - (cur.idle - c.prevCPU.idle)
			rep.CPU.Usage = clampPct(float64(busy) / float64(cur.total-c.prevCPU.total) * 100)
		}
		// per logical processor deltas (Task Manager style view)
		if len(cur.cores) > 0 && len(cur.cores) == len(c.prevCPU.cores) {
			per := make([]float64, len(cur.cores))
			for i := range cur.cores {
				dt := cur.cores[i].total - c.prevCPU.cores[i].total
				di := cur.cores[i].idle - c.prevCPU.cores[i].idle
				if dt > 0 && dt >= di {
					per[i] = clampPct(float64(dt-di) / float64(dt) * 100)
				}
			}
			rep.CPU.PerCore = per
			if rep.CPU.Cores == 0 {
				rep.CPU.Cores = len(per)
			}
		}
		c.prevCPU = cur
	}

	// Network rate is the delta since the previous sample.
	if cur, err := readNet(); err == nil {
		elapsed := now.Sub(c.prevAt).Seconds()
		if elapsed > 0.2 {
			if cur.rx >= c.prevNet.rx {
				rep.Network.RxRate = float64(cur.rx-c.prevNet.rx) / elapsed
			}
			if cur.tx >= c.prevNet.tx {
				rep.Network.TxRate = float64(cur.tx-c.prevNet.tx) / elapsed
			}
			c.prevNet = cur
			c.prevAt = now
		}
		rep.Network.RxBytes = cur.rx
		rep.Network.TxBytes = cur.tx
	}

	if mem, err := readMemory(); err == nil {
		if mem.Total > 0 {
			mem.Percent = clampPct(float64(mem.Used) / float64(mem.Total) * 100)
		}
		rep.Memory = mem
	}
	if sw, err := readSwap(); err == nil {
		if sw.Total > 0 {
			sw.Percent = clampPct(float64(sw.Used) / float64(sw.Total) * 100)
		}
		rep.Swap = sw
	}
	if disks, err := readDisks(); err == nil {
		var total, used uint64
		for i := range disks {
			if disks[i].Total > 0 {
				disks[i].Percent = clampPct(float64(disks[i].Used) / float64(disks[i].Total) * 100)
			}
			total += disks[i].Total
			used += disks[i].Used
		}
		rep.Disks = disks
		rep.Disk = protocol.DiskUsage{Total: total, Used: used, Count: len(disks)}
		if total > 0 {
			rep.Disk.Percent = clampPct(float64(used) / float64(total) * 100)
		}
	}
	return rep
}

func hostname() string {
	if h, err := os.Hostname(); err == nil && h != "" {
		return h
	}
	return "unknown"
}

func clampPct(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return math.Round(v*10) / 10
}
