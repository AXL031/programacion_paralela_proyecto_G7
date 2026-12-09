package telemetry

import (
	"runtime"
	"syscall"
	"time"
	"unsafe"
)

var getProcessMemoryInfo = syscall.NewLazyDLL("kernel32.dll").NewProc("K32GetProcessMemoryInfo")

// Matches PROCESS_MEMORY_COUNTERS. The working set is the resident memory.
type processMemoryCounters struct {
	size               uint32
	pageFaultCount     uint32
	peakWorkingSetSize uintptr
	workingSetSize     uintptr
	quotaPeakPagedPool uintptr
	quotaPagedPool     uintptr
	quotaPeakNonPaged  uintptr
	quotaNonPaged      uintptr
	pagefileUsage      uintptr
	peakPagefileUsage  uintptr
}

func processSample() (Sample, float64) {
	s := Sample{At: time.Now().UTC()}
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	s.HeapBytes = mem.HeapAlloc
	process, err := syscall.GetCurrentProcess()
	if err != nil {
		return s, 0
	}
	var created, exited, kernel, user syscall.Filetime
	if err := syscall.GetProcessTimes(process, &created, &exited, &kernel, &user); err != nil {
		return s, 0
	}
	// Kernel and user FILETIMEs are durations in units of 100 ns.
	kernelTicks := uint64(kernel.HighDateTime)<<32 | uint64(kernel.LowDateTime)
	userTicks := uint64(user.HighDateTime)<<32 | uint64(user.LowDateTime)
	cpu := float64(kernelTicks+userTicks) / 1e7
	var counters processMemoryCounters
	counters.size = uint32(unsafe.Sizeof(counters))
	if getProcessMemoryInfo.Find() != nil {
		return s, cpu
	}
	ok, _, _ := getProcessMemoryInfo.Call(uintptr(process), uintptr(unsafe.Pointer(&counters)), uintptr(counters.size))
	if ok != 0 {
		s.RSSBytes = uint64(counters.workingSetSize)
		s.Available = s.RSSBytes > 0
	}
	return s, cpu
}
