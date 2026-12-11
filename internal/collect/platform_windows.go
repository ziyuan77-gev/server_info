//go:build windows

package collect

import (
	"errors"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"github.com/ziyuan77-gev/server_info/internal/protocol"
)

var (
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	advapi32 = syscall.NewLazyDLL("advapi32.dll")
	iphlpapi = syscall.NewLazyDLL("iphlpapi.dll")
	ntdll    = syscall.NewLazyDLL("ntdll.dll")

	procGetSystemTimes       = kernel32.NewProc("GetSystemTimes")
	procGlobalMemoryStatusEx = kernel32.NewProc("GlobalMemoryStatusEx")
	procGetTickCount64       = kernel32.NewProc("GetTickCount64")
	procGetLogicalDriveStr   = kernel32.NewProc("GetLogicalDriveStringsW")
	procGetDriveTypeW        = kernel32.NewProc("GetDriveTypeW")
	procGetDiskFreeSpaceExW  = kernel32.NewProc("GetDiskFreeSpaceExW")
	procGetIfTable           = iphlpapi.NewProc("GetIfTable")
	procNtQuerySystemInfo    = ntdll.NewProc("NtQuerySystemInformation")
	procRegOpenKeyExW        = advapi32.NewProc("RegOpenKeyExW")
	procRegQueryValueExW     = advapi32.NewProc("RegQueryValueExW")
	procRegCloseKey          = advapi32.NewProc("RegCloseKey")
)

const (
	hkeyLocalMachine = 0x80000002 // HKEY_LOCAL_MACHINE
	keyRead          = 0x20019
	driveFixed       = 3

	ifTypeSoftwareLoopback = 24

	systemProcessorPerfInfoClass = 8
)

// systemProcessorPerformanceInformation mirrors the Win32 struct returned for
// SystemProcessorPerformanceInformation (48 bytes per logical processor).
type systemProcessorPerformanceInformation struct {
	IdleTime       int64
	KernelTime     int64
	UserTime       int64
	DpcTime        int64
	InterruptTime  int64
	InterruptCount uint32
	_              uint32
}

type filetime struct {
	Low  uint32
	High uint32
}

func (f filetime) uint64() uint64 {
	return uint64(f.High)<<32 | uint64(f.Low)
}

type memoryStatusEx struct {
	Length               uint32
	MemoryLoad           uint32
	TotalPhys            uint64
	AvailPhys            uint64
	TotalPageFile        uint64
	AvailPageFile        uint64
	TotalVirtual         uint64
	AvailVirtual         uint64
	AvailExtendedVirtual uint64
}

// mibIfRow mirrors the Win32 MIB_IFROW structure (860 bytes).
type mibIfRow struct {
	Name            [256]uint16
	Index           uint32
	Type            uint32
	MTU             uint32
	Speed           uint32
	PhysAddrLen     uint32
	PhysAddr        [8]byte
	AdminStatus     uint32
	OperStatus      uint32
	LastChange      uint32
	InOctets        uint32
	InUcastPkts     uint32
	InNUcastPkts    uint32
	InDiscards      uint32
	InErrors        uint32
	InUnknownProtos uint32
	OutOctets       uint32
	OutUcastPkts    uint32
	OutNUcastPkts   uint32
	OutDiscards     uint32
	OutErrors       uint32
	OutQLen         uint32
	DescrLen        uint32
	Descr           [256]byte
}

func readCPUTimes() (cpuTimes, error) {
	var idle, kernel, user filetime
	r, _, err := procGetSystemTimes.Call(
		uintptr(unsafe.Pointer(&idle)),
		uintptr(unsafe.Pointer(&kernel)),
		uintptr(unsafe.Pointer(&user)),
	)
	if r == 0 {
		return cpuTimes{}, err
	}
	// Kernel time already includes idle time.
	return cpuTimes{
		idle:  idle.uint64(),
		total: kernel.uint64() + user.uint64(),
		cores: readPerCoreTimes(),
	}, nil
}

// readPerCoreTimes queries per-logical-processor idle/kernel/user counters.
func readPerCoreTimes() []cpuCore {
	n := runtime.NumCPU()
	if n <= 0 {
		return nil
	}
	buf := make([]systemProcessorPerformanceInformation, n)
	var ret uint32
	status, _, _ := procNtQuerySystemInfo.Call(
		systemProcessorPerfInfoClass,
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(int(unsafe.Sizeof(buf[0]))*n),
		uintptr(unsafe.Pointer(&ret)),
	)
	if int32(status) < 0 {
		return nil
	}
	count := int(ret) / int(unsafe.Sizeof(buf[0]))
	if count <= 0 || count > n {
		count = n
	}
	cores := make([]cpuCore, 0, count)
	for i := 0; i < count; i++ {
		cores = append(cores, cpuCore{
			idle:  uint64(buf[i].IdleTime),
			total: uint64(buf[i].KernelTime + buf[i].UserTime),
		})
	}
	return cores
}

func memoryStatus() (memoryStatusEx, error) {
	var m memoryStatusEx
	m.Length = uint32(unsafe.Sizeof(m))
	r, _, err := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&m)))
	if r == 0 {
		return m, err
	}
	return m, nil
}

func readMemory() (protocol.Memory, error) {
	m, err := memoryStatus()
	if err != nil {
		return protocol.Memory{}, err
	}
	if m.TotalPhys == 0 {
		return protocol.Memory{}, errors.New("no physical memory reported")
	}
	return protocol.Memory{
		Total:     m.TotalPhys,
		Used:      m.TotalPhys - m.AvailPhys,
		Available: m.AvailPhys,
	}, nil
}

// readSwap approximates the page file: commit limit minus physical memory.
func readSwap() (protocol.Swap, error) {
	m, err := memoryStatus()
	if err != nil {
		return protocol.Swap{}, err
	}
	if m.TotalPageFile <= m.TotalPhys {
		return protocol.Swap{}, nil
	}
	total := m.TotalPageFile - m.TotalPhys
	committed := m.TotalPageFile - m.AvailPageFile
	physUsed := m.TotalPhys - m.AvailPhys
	used := uint64(0)
	if committed > physUsed {
		used = committed - physUsed
	}
	if used > total {
		used = total
	}
	return protocol.Swap{Total: total, Used: used}, nil
}

func readDisks() ([]protocol.Disk, error) {
	buf := make([]uint16, 512)
	n, _, err := procGetLogicalDriveStr.Call(uintptr(len(buf)), uintptr(unsafe.Pointer(&buf[0])))
	if n == 0 {
		return nil, err
	}
	disks := make([]protocol.Disk, 0, 4)
	start := 0
	for i := 0; i < int(n); i++ {
		if buf[i] != 0 {
			continue
		}
		if i == start {
			break
		}
		root := syscall.UTF16ToString(buf[start:i])
		start = i + 1
		rootPtr, err := syscall.UTF16PtrFromString(root)
		if err != nil {
			continue
		}
		t, _, _ := procGetDriveTypeW.Call(uintptr(unsafe.Pointer(rootPtr)))
		if uint32(t) != driveFixed {
			continue
		}
		var freeAvail, total, totalFree uint64
		r, _, _ := procGetDiskFreeSpaceExW.Call(
			uintptr(unsafe.Pointer(rootPtr)),
			uintptr(unsafe.Pointer(&freeAvail)),
			uintptr(unsafe.Pointer(&total)),
			uintptr(unsafe.Pointer(&totalFree)),
		)
		if r == 0 || total == 0 {
			continue
		}
		disks = append(disks, protocol.Disk{
			Mount:  strings.TrimRight(root, `\`),
			Device: strings.TrimRight(root, `\`),
			FSType: "ntfs",
			Total:  total,
			Used:   total - totalFree,
			Free:   freeAvail,
		})
	}
	return disks, nil
}

func readLoad() *protocol.Load { return nil }

func readUptime() uint64 {
	ms, _, _ := procGetTickCount64.Call()
	return uint64(ms) / 1000
}

func readNet() (netCounters, error) {
	var size uint32
	procGetIfTable.Call(0, uintptr(unsafe.Pointer(&size)), 0)
	if size == 0 {
		return netCounters{}, errors.New("GetIfTable size probe failed")
	}
	buf := make([]byte, size)
	r, _, err := procGetIfTable.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)), 0)
	if r != 0 {
		return netCounters{}, err
	}
	count := *(*uint32)(unsafe.Pointer(&buf[0]))
	rowSize := int(unsafe.Sizeof(mibIfRow{}))
	if count == 0 || 4+int(count)*rowSize > len(buf) {
		return netCounters{}, nil
	}
	rows := unsafe.Slice((*mibIfRow)(unsafe.Pointer(&buf[4])), int(count))
	var c netCounters
	for i := range rows {
		if rows[i].Type == ifTypeSoftwareLoopback {
			continue
		}
		c.rx += uint64(rows[i].InOctets)
		c.tx += uint64(rows[i].OutOctets)
	}
	return c, nil
}

func regReadString(subkey, name string) string {
	var h syscall.Handle
	path, err := syscall.UTF16PtrFromString(subkey)
	if err != nil {
		return ""
	}
	r, _, _ := procRegOpenKeyExW.Call(uintptr(hkeyLocalMachine), uintptr(unsafe.Pointer(path)),
		0, keyRead, uintptr(unsafe.Pointer(&h)))
	if r != 0 {
		return ""
	}
	defer procRegCloseKey.Call(uintptr(h))

	namePtr, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return ""
	}
	var typ uint32
	var buf [1024]uint16
	size := uint32(len(buf) * 2)
	r, _, _ = procRegQueryValueExW.Call(uintptr(h), uintptr(unsafe.Pointer(namePtr)), 0,
		uintptr(unsafe.Pointer(&typ)), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)))
	if r != 0 {
		return ""
	}
	return strings.TrimSpace(strings.TrimRight(syscall.UTF16ToString(buf[:]), "\x00"))
}

func osInfo() (string, string) {
	const cv = `SOFTWARE\Microsoft\Windows NT\CurrentVersion`
	name := regReadString(cv, "ProductName")
	build := regReadString(cv, "CurrentBuildNumber")
	display := regReadString(cv, "DisplayVersion")
	if name == "" {
		name = "Windows"
	}
	if buildNum := atoiSafe(build); buildNum >= 22000 && strings.Contains(name, "Windows 10") {
		name = strings.Replace(name, "Windows 10", "Windows 11", 1)
	}
	if display != "" {
		name += " " + display
	}
	if build != "" {
		build = "build " + build
	}
	return name, build
}

func cpuModel() string {
	return regReadString(`HARDWARE\DESCRIPTION\System\CentralProcessor\0`, "ProcessorNameString")
}

func atoiSafe(s string) int {
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0
		}
		n = n*10 + int(r-'0')
	}
	return n
}
