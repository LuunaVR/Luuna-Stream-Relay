package control

import (
	"runtime"
	"runtime/metrics"
	"time"
)

var processStart = time.Now()

// SystemStats are measured values about the relay process itself. Nothing is
// estimated beyond what the Go runtime reports; a value the runtime cannot
// provide is reported as null, never invented.
type SystemStats struct {
	UptimeSeconds float64  `json:"uptimeSeconds"`
	Goroutines    int      `json:"goroutines"`
	HeapBytes     uint64   `json:"heapAllocBytes"` // live + not yet collected Go heap
	RuntimeBytes  *uint64  `json:"runtimeMemoryBytes"`
	GCCycles      uint32   `json:"gcCycles"`
	CPUSeconds    *float64 `json:"cpuSeconds"` // busy CPU time of this process as accounted by the Go runtime (application + GC + scavenger; idle time excluded)
	NumCPU        int      `json:"numCPU"`
}

// ReadSystemStats samples the runtime.
func ReadSystemStats() SystemStats {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	st := SystemStats{
		UptimeSeconds: time.Since(processStart).Seconds(),
		Goroutines:    runtime.NumGoroutine(),
		HeapBytes:     ms.HeapAlloc,
		GCCycles:      ms.NumGC,
		NumCPU:        runtime.NumCPU(),
	}
	// "total" would include idle time on every logical CPU, so the busy classes
	// are summed instead.
	samples := []metrics.Sample{
		{Name: "/cpu/classes/user:cpu-seconds"},
		{Name: "/cpu/classes/gc/total:cpu-seconds"},
		{Name: "/cpu/classes/scavenge/total:cpu-seconds"},
		{Name: "/memory/classes/total:bytes"},
	}
	metrics.Read(samples)
	busy, ok := 0.0, true
	for _, s := range samples[:3] {
		if s.Value.Kind() != metrics.KindFloat64 {
			ok = false
			break
		}
		busy += s.Value.Float64()
	}
	if ok {
		st.CPUSeconds = &busy
	}
	if samples[3].Value.Kind() == metrics.KindUint64 {
		v := samples[3].Value.Uint64()
		st.RuntimeBytes = &v
	}
	return st
}
