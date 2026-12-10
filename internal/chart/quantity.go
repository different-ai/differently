package chart

import (
	"math"
	"strconv"
	"strings"
)

// quantitySuffixes are the suffixes of a Kubernetes quantity, binary first
// so "Mi" is never read as "M".
var quantitySuffixes = []struct {
	suffix string
	scale  float64
}{
	{"Ki", 1 << 10}, {"Mi", 1 << 20}, {"Gi", 1 << 30}, {"Ti", 1 << 40}, {"Pi", 1 << 50}, {"Ei", 1 << 60},
	{"n", 1e-9}, {"u", 1e-6}, {"m", 1e-3}, {"k", 1e3}, {"M", 1e6}, {"G", 1e9}, {"T", 1e12}, {"P", 1e15}, {"E", 1e18},
}

// Quantity reads a Kubernetes quantity ("250m", "1.5", "512Mi", "2G") in
// base units: cores for CPU, bytes for memory and storage.
func Quantity(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	scale := 1.0
	for _, q := range quantitySuffixes {
		if strings.HasSuffix(s, q.suffix) {
			s, scale = strings.TrimSuffix(s, q.suffix), q.scale
			break
		}
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || v < 0 || math.IsInf(v, 0) || math.IsNaN(v) {
		return 0, false
	}
	return v * scale, true
}
