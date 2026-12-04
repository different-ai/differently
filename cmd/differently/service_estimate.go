package main

import (
	"fmt"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/needs"
)

// Match the provisioned class from the recipe. A new class needs its own
// reference rate. Prices use the same reference regions as cluster compute.
var serviceHourlyUSD = map[string]float64{
	"db.t4g.medium": .065, "db.m7g.large": .168, "db.m7g.xlarge": .337,
	"cache.t4g.small": .0256, "cache.m7g.large": .1264, "cache.r7g.large": .1752,
	"B_Standard_B2s": .068, "GP_Standard_D2ads_v5": 2 * .0855, "GP_Standard_D4ads_v5": 4 * .0855,
	"Balanced_B1": .032, "Balanced_B5": .156, "Balanced_B10": .315,
	"db-custom-1-3840": .0413 + 3.75*.007, "db-custom-2-7680": 2*.0413 + 7.5*.007, "db-custom-4-15360": 4*.0413 + 15*.007,
	"CUSTOM_PICO": .0308, "STANDARD_SMALL": .1425, "HIGHMEM_MEDIUM": .1923,
}

func managedServiceEstimate(cloud string, n needs.ResolvedNeed) *cloudEstimate {
	if n.Type != "mysql" && n.Type != "redis" {
		return nil
	}
	size, _ := n.Values["size"].(string)
	var class string
	for _, override := range n.Overrides {
		if override.Name == "size" {
			class = override.Classes[size]
			break
		}
	}
	hourly, ok := serviceHourlyUSD[class]
	if !ok {
		return nil
	}
	count := 1
	if n.Values["highAvailability"] == true {
		count = 2
	}
	perServer := 730 * hourly
	basis := fmt.Sprintf("%d × %s, USD %g/hour for 730 hours", count, class, hourly)
	if n.Type == "mysql" {
		gib, _ := n.Values["storageGiB"].(int)
		disk := map[string]float64{"aws": .115, "azure": .115, "gcp": .17}[cloud]
		if gib <= 0 || disk == 0 {
			return nil
		}
		perServer += float64(gib) * disk
		basis += fmt.Sprintf(" plus %d GiB at USD %g/GiB-month per server", gib, disk)
	}
	e := referenceEstimate(float64(count)*perServer, basis+". Uses "+referenceClusterRates[cloud].region+" reference rates (Dec 2026). Backups, I/O and network usage extra.")
	e.Quantity, e.Rate = fmt.Sprintf("%d × %s", count, class), fmt.Sprintf("USD %g/hour", hourly)
	if n.Type == "mysql" {
		gib, _ := n.Values["storageGiB"].(int)
		e.Quantity += fmt.Sprintf(" + %d GiB", gib)
		e.Rate += fmt.Sprintf(" + USD %g/GiB-month", map[string]float64{"aws": .115, "azure": .115, "gcp": .17}[cloud])
	}
	return e
}

func referenceEstimate(monthly float64, basis string) *cloudEstimate {
	return &cloudEstimate{componentEstimate: componentEstimate{Currency: "USD", Monthly: fmt.Sprintf("%.2f", monthly)}, Basis: basis}
}

// The bundled evaluation database requests 10 GiB. The default storage class
// belongs to the installation, so name the assumed disk in the estimate.
func databaseVolumeEstimate(cloud string) *cloudEstimate {
	var e *cloudEstimate
	switch cloud {
	case "aws":
		e = referenceEstimate(.80, "10 GiB of gp3 at us-east-1 reference rates. Compute shares the cluster.")
		e.Quantity, e.Rate = "10 GiB gp3 volume", "USD 0.08/GiB-month"
	case "azure":
		e = referenceEstimate(1.20, "10 GiB allocated to a 16 GiB E3 Standard SSD LRS disk at eastus reference rates. Compute shares the cluster.")
		e.Quantity, e.Rate = "1 × E3 Standard SSD (16 GiB)", "USD 1.20/month"
	case "gcp":
		e = referenceEstimate(1.00, "10 GiB of zonal balanced persistent disk at us-central1 reference rates. Compute shares the cluster.")
		e.Quantity, e.Rate = "10 GiB balanced disk", "USD 0.10/GiB-month"
	}
	return e
}

func serviceEstimate(m *manifest.Manifest, stackName string, stack chart.Stack, role, kind, supply string) *cloudEstimate {
	target, ok := m.Targets[stack.Target]
	if !ok {
		return nil
	}
	if supply == chart.Container && kind == "mysql" {
		return databaseVolumeEstimate(target.Cloud)
	}
	if supply != chart.Managed {
		return nil
	}
	t := needs.Target{Name: stack.Target, Cloud: target.Cloud, Location: target.Location, Account: target.Account}
	ask := stack.Needs[role]
	item, err := resolveManagedOn(m.Installation, stackName, stack, t, chart.NeedUse{Name: role, Type: kind}, &ask)
	if err != nil {
		return nil
	}
	return managedServiceEstimate(t.Cloud, item)
}

// resolveManagedOn is the recipe a managed need comes to on one target, from
// internal/needs alone: no tool runs and no cloud is read. settings are the
// stack's own for the need; nil is the profile alone.
func resolveManagedOn(installation, name string, stack chart.Stack, t needs.Target, n chart.NeedUse, settings *chart.StackNeed) (needs.ResolvedNeed, error) {
	if installation == "" {
		installation = "installation"
	}
	need := needs.Need{Type: n.Type, Version: n.Version, Provider: needs.ProviderManaged}
	if settings != nil {
		need.Overrides = overrides(*settings)
	}
	res, err := (&needs.Engine{}).Resolve(needs.Request{
		Installation: installation, Stack: name, StackVersion: stack.Version, Profile: stack.Profile, Target: t,
		Needs: map[string]needs.Need{n.Name: need},
	})
	if err != nil || len(res.Needs) != 1 {
		return needs.ResolvedNeed{Role: n.Name, Type: n.Type}, err
	}
	return res.Needs[0], nil
}
