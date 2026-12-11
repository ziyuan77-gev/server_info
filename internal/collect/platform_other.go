//go:build !linux && !windows

package collect

import (
	"errors"

	"github.com/ziyuan77-gev/server_info/internal/protocol"
)

var errUnsupported = errors.New("platform not supported")

func readCPUTimes() (cpuTimes, error)      { return cpuTimes{}, errUnsupported }
func readMemory() (protocol.Memory, error) { return protocol.Memory{}, errUnsupported }
func readSwap() (protocol.Swap, error)     { return protocol.Swap{}, errUnsupported }
func readDisks() ([]protocol.Disk, error)  { return nil, errUnsupported }
func readLoad() *protocol.Load             { return nil }
func readUptime() uint64                   { return 0 }
func readNet() (netCounters, error)        { return netCounters{}, errUnsupported }
func osInfo() (string, string)             { return "unknown", "" }
func cpuModel() string                     { return "" }
