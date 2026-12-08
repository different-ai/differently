package cloudrun

import (
	"fmt"
	"math"
	"strconv"

	"github.com/different-ai/differently/internal/chart"
)

// Cloud Run's sizes (cloud.google.com/run/docs/configuring/services/cpu and
// .../memory-limits, read on 2026-12-07). A service in the second
// generation environment, which NFS and Cloud Storage mounts need, takes a
// whole number of CPUs from this list, at least 512 MiB, and memory within
// the range each CPU allows. Fractions of a CPU need the first generation
// and one request at a time, so a request below one CPU is rounded up to
// one.
var cpuSizes = []struct {
	cpu            int
	minMiB, maxMiB int
}{
	{1, 512, 4 << 10},
	{2, 512, 8 << 10},
	{4, 2 << 10, 16 << 10},
	{6, 4 << 10, 24 << 10},
	{8, 4 << 10, 32 << 10},
}

// What a container that asks for nothing gets: what a Cloud Run service
// gets by default.
const (
	defaultCPU    = 1
	defaultMemMiB = 512
)

// size is a container's CPU and memory on Cloud Run: its requests rounded
// up to the nearest pair Cloud Run allows. A request no pair holds is
// refused, with why.
func size(cpu, memory string) (cpus int, mib int, err error) {
	cores, mem := float64(defaultCPU), float64(defaultMemMiB)*(1<<20)
	if cpu != "" {
		v, ok := chart.Quantity(cpu)
		if !ok {
			return 0, 0, fmt.Errorf("asks for %q CPU, which is not a quantity", cpu)
		}
		cores = v
	}
	if memory != "" {
		v, ok := chart.Quantity(memory)
		if !ok {
			return 0, 0, fmt.Errorf("asks for %q of memory, which is not a quantity", memory)
		}
		mem = v
	}
	mib = int(math.Ceil(mem / (1 << 20)))
	for _, s := range cpuSizes {
		if float64(s.cpu) < cores-1e-9 || mib > s.maxMiB {
			continue
		}
		return s.cpu, max(mib, s.minMiB), nil
	}
	top := cpuSizes[len(cpuSizes)-1]
	if cores > float64(top.cpu) {
		return 0, 0, fmt.Errorf("asks for %s CPU, and a Cloud Run instance has at most %d", trim(cores), top.cpu)
	}
	return 0, 0, fmt.Errorf("asks for %s of memory, and a Cloud Run instance has at most 32 GiB", memory)
}

func trim(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

// memoryText writes MiB the way Cloud Run's API takes it.
func memoryText(mib int) string {
	if mib%1024 == 0 {
		return strconv.Itoa(mib/1024) + "Gi"
	}
	return strconv.Itoa(mib) + "Mi"
}
