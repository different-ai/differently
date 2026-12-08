package ecs

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// A Fargate task's size: CPU units (1024 to a vCPU) and memory in MiB, from
// the pairs Fargate accepts on Linux (the Amazon ECS developer guide, "Task
// CPU and memory", read on 2026-12-07).
type size struct{ CPU, Memory int }

// fargateCPU are the CPU sizes, each with the memory it takes: from Min to
// Max in steps of Step MiB.
var fargateCPU = []struct{ CPU, Min, Max, Step int }{
	{256, 512, 2048, 0},
	{512, 1024, 4096, 1024},
	{1024, 2048, 8192, 1024},
	{2048, 4096, 16384, 1024},
	{4096, 8192, 30720, 1024},
	{8192, 16384, 61440, 4096},
	{16384, 32768, 122880, 8192},
}

// memories are the memory sizes one CPU size takes.
func memories(cpu int) []int {
	for _, c := range fargateCPU {
		if c.CPU != cpu {
			continue
		}
		if c.Step == 0 {
			return []int{512, 1024, 2048}
		}
		var out []int
		for m := c.Min; m <= c.Max; m += c.Step {
			out = append(out, m)
		}
		return out
	}
	return nil
}

// fargateSize rounds what a task asks for up to the smallest size Fargate
// runs: CPU in millicores and memory in MiB. A task that asks for more than
// the largest size cannot run on Fargate, and the error says why.
func fargateSize(milliCPU, memoryMiB int) (size, error) {
	units := int(math.Ceil(float64(milliCPU) * 1024 / 1000))
	for _, c := range fargateCPU {
		if c.CPU < units {
			continue
		}
		for _, m := range memories(c.CPU) {
			if m >= memoryMiB {
				return size{c.CPU, m}, nil
			}
		}
	}
	return size{}, fmt.Errorf("asks for %s and %d MiB, more than Fargate's largest task: 16 vCPU with 120 GiB", cpuWords(milliCPU), memoryMiB)
}

func cpuWords(milli int) string {
	if milli%1000 == 0 {
		return strconv.Itoa(milli/1000) + " vCPU"
	}
	return strconv.Itoa(milli) + "m"
}

// milliCPU reads a Kubernetes CPU quantity ("250m", "0.5", "2") as
// millicores; "" is 0.
func milliCPU(q string) (int, error) {
	q = strings.TrimSpace(q)
	if q == "" {
		return 0, nil
	}
	if n, ok := strings.CutSuffix(q, "m"); ok {
		v, err := strconv.ParseFloat(n, 64)
		if err != nil || v < 0 {
			return 0, fmt.Errorf("CPU %q is not a quantity", q)
		}
		return int(math.Ceil(v)), nil
	}
	v, err := strconv.ParseFloat(q, 64)
	if err != nil || v < 0 {
		return 0, fmt.Errorf("CPU %q is not a quantity", q)
	}
	return int(math.Ceil(v * 1000)), nil
}

// memoryUnits are Kubernetes's suffixes, in bytes.
var memoryUnits = []struct {
	suffix string
	bytes  float64
}{
	{"Ki", 1 << 10}, {"Mi", 1 << 20}, {"Gi", 1 << 30}, {"Ti", 1 << 40},
	{"k", 1e3}, {"K", 1e3}, {"M", 1e6}, {"G", 1e9}, {"T", 1e12},
}

// memoryMiB reads a Kubernetes memory quantity ("512Mi", "1Gi", "1G",
// "536870912") as MiB, rounded up; "" is 0.
func memoryMiB(q string) (int, error) {
	q = strings.TrimSpace(q)
	if q == "" {
		return 0, nil
	}
	mult := 1.0
	for _, u := range memoryUnits {
		if n, ok := strings.CutSuffix(q, u.suffix); ok {
			q, mult = n, u.bytes
			break
		}
	}
	v, err := strconv.ParseFloat(q, 64)
	if err != nil || v < 0 {
		return 0, fmt.Errorf("memory %q is not a quantity", q)
	}
	return int(math.Ceil(v * mult / (1 << 20))), nil
}
