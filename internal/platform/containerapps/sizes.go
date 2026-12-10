package containerapps

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/platform"
)

// Container Apps gives an app CPU and memory in fixed pairs: 0.25 vCPU and
// 0.5 GiB, then up by 0.25 vCPU and 0.5 GiB, to 4 vCPU and 8 GiB on the
// Consumption profile, summed over the app's containers
// (https://learn.microsoft.com/en-us/azure/container-apps/containers).
const (
	cpuStep   = 0.25
	maxCPU    = 4.0
	gibPerCPU = 2.0
)

// size is one container's share of an allowed pair.
type size struct {
	CPU    float64
	Memory string
}

// sizeOf rounds a container's requests up to the smallest share that holds
// both: a multiple of 0.25 vCPU with twice that in GiB. A container that
// asks for nothing gets the smallest share.
func sizeOf(cpu, memory string) (float64, error) {
	c, err := parseCPU(cpu)
	if err != nil {
		return 0, err
	}
	m, err := parseMemory(memory)
	if err != nil {
		return 0, err
	}
	need := math.Max(c, m/gibPerCPU)
	steps := math.Ceil(need/cpuStep - 1e-9)
	if steps < 1 {
		steps = 1
	}
	return steps * cpuStep, nil
}

// memoryOf is the memory of a share of cpu vCPU.
func memoryOf(cpu float64) string {
	return strconv.FormatFloat(cpu*gibPerCPU, 'f', -1, 64) + "Gi"
}

// parseCPU reads a Kubernetes CPU quantity in cores: "500m", "1", "0.5".
func parseCPU(q string) (float64, error) {
	q = strings.TrimSpace(q)
	if q == "" {
		return 0, nil
	}
	if milli, ok := strings.CutSuffix(q, "m"); ok {
		n, err := strconv.ParseFloat(milli, 64)
		if err != nil || n < 0 {
			return 0, fmt.Errorf("CPU %q is not a quantity Differently reads", q)
		}
		return n / 1000, nil
	}
	n, err := strconv.ParseFloat(q, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("CPU %q is not a quantity Differently reads", q)
	}
	return n, nil
}

// memoryUnits are Kubernetes' suffixes, in bytes.
var memoryUnits = []struct {
	suffix string
	bytes  float64
}{
	{"Ki", 1 << 10}, {"Mi", 1 << 20}, {"Gi", 1 << 30}, {"Ti", 1 << 40},
	{"k", 1e3}, {"K", 1e3}, {"M", 1e6}, {"G", 1e9}, {"T", 1e12},
}

// parseMemory reads a Kubernetes memory quantity in GiB: "512Mi", "1Gi",
// "1G", "268435456".
func parseMemory(q string) (float64, error) {
	q = strings.TrimSpace(q)
	if q == "" {
		return 0, nil
	}
	for _, u := range memoryUnits {
		if n, ok := strings.CutSuffix(q, u.suffix); ok {
			v, err := strconv.ParseFloat(n, 64)
			if err != nil || v < 0 {
				return 0, fmt.Errorf("memory %q is not a quantity Differently reads", q)
			}
			return v * u.bytes / (1 << 30), nil
		}
	}
	v, err := strconv.ParseFloat(q, 64)
	if err != nil || v < 0 {
		return 0, fmt.Errorf("memory %q is not a quantity Differently reads", q)
	}
	return v / (1 << 30), nil
}

// gib reads a volume's size in whole GiB, rounded up: an Azure file share's
// quota.
func gib(q string) (int, error) {
	v, err := parseMemory(q)
	if err != nil {
		return 0, fmt.Errorf("size %q is not a quantity Differently reads", q)
	}
	n := int(math.Ceil(v - 1e-9))
	if n < 1 {
		n = 1
	}
	return n, nil
}

// AppSize is one container app as Container Apps bills it, for an
// estimate.
type AppSize struct {
	// Workload is the chart's Deployment it runs: "Deployment web".
	Workload string
	// MinReplicas and MaxReplicas are its scale, as Translate writes it.
	MinReplicas, MaxReplicas int
	// CPU is the vCPU one replica is given, its containers' shares summed.
	CPU float64
}

// MemoryGiB is the memory one replica is given: twice its vCPU.
func (a AppSize) MemoryGiB() float64 { return a.CPU * gibPerCPU }

// Sizes are the chart's services as Container Apps would run them, for an
// estimate: each app's replicas and what one replica is given, read from
// the chart alone by the rules Translate follows. Nothing else of an app
// is worked out, and nothing is asked of a cloud.
func Sizes(p *chart.Portable) ([]AppSize, error) {
	if fit := p.Fit(platform.ContainerApps); !fit.Runs {
		return nil, errors.New(strings.Join(append([]string{"the chart cannot run on Azure Container Apps:"}, fit.Reasons...), "\n"))
	}
	var out []AppSize
	for i := range p.Objects {
		o := &p.Objects[i]
		if o.Role != chart.RoleService || o.Workload == nil {
			continue
		}
		min, max, _, err := scale(o.Workload)
		if err != nil {
			return nil, fmt.Errorf("%s %v", o, err)
		}
		cpu, err := replicaCPU(o)
		if err != nil {
			return nil, err
		}
		if cpu > maxCPU {
			return nil, errors.New(tooBig(o, cpu))
		}
		out = append(out, AppSize{Workload: o.String(), MinReplicas: min, MaxReplicas: max, CPU: cpu})
	}
	return out, nil
}
