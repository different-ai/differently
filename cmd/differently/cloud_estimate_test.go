package main

import (
	"strings"
	"testing"
)

func TestCloudClusterEstimate(t *testing.T) {
	for _, tc := range []struct {
		cloud, location, size, machine, monthly string
		count                                   int
	}{
		{"aws", "us-east-1", "standard", "", "353.32", 2},
		{"azure", "eastus", "standard", "", "280.32", 2},
		{"gcp", "us-central1-a", "standard", "", "268.67", 2},
		{"gcp", "us-central1", "standard", "", "660.02", 2},
		{"aws", "eu-west-1", "large", "m6i.large", "143.08", 1},
		{"aws", "us-east-1", "small", "p5.48xlarge", "", 1},
	} {
		f := infraFile{Cluster: infraCluster{Nodes: infraNodes{Size: tc.size, Count: tc.count}}}
		got := f.clusterEstimate(infraTarget{Cloud: tc.cloud, Location: tc.location, MachineType: tc.machine})
		if tc.monthly == "" {
			if got != nil {
				t.Errorf("invented price for %s: %+v", tc.machine, got)
			}
			continue
		}
		if got == nil || got.Monthly != tc.monthly || got.Currency != "USD" || !strings.Contains(got.Basis, "730") {
			t.Errorf("%s %s: want %s, got %+v", tc.cloud, tc.location, tc.monthly, got)
		}
	}
}
