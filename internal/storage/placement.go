package storage

import (
	"slices"
	"strings"

	"github.com/different-ai/differently/pkg/api"
)

type ComputeCandidate struct{ Pool, Region string }

func StorageRegion(p api.StoragePool) string {
	if p.ComputeRegion != "" {
		return p.ComputeRegion
	}
	return p.Region
}

func Satisfies(p api.StoragePool, r api.StorageRequirements) []string {
	var reasons []string
	if r.Pool != "" && r.Pool != p.Name {
		reasons = append(reasons, "outside the requested pool")
	}
	if len(r.Providers) != 0 && !slices.Contains(r.Providers, p.Provider) {
		reasons = append(reasons, "provider is not approved")
	}
	if len(r.Regions) != 0 && !containsRegion(r.Regions, p.Region) {
		reasons = append(reasons, "outside approved storage regions")
	}
	for _, residency := range r.Residency {
		if !slices.Contains(p.Residency, residency) {
			reasons = append(reasons, "missing residency "+residency)
		}
	}
	return reasons
}

func ValidatePlacement(req api.StoragePlacement) error {
	switch req.CoLocation {
	case "", "prefer", "require":
	default:
		return api.Errorf(api.CodeInvalidRequest, "coLocation must be prefer or require")
	}
	if (req.Compute != nil && req.ComputePool != "") || (req.CoLocation != "" && req.Compute == nil && req.ComputePool == "") {
		return api.Errorf(api.CodeInvalidRequest, "co-location needs exactly one compute request or execution pool")
	}
	return nil
}

func Place(pools []api.StoragePool, req api.StoragePlacement, policies []api.PlacementPolicy, compute []ComputeCandidate) api.StoragePlacementResult {
	out := api.StoragePlacementResult{Candidates: []api.StoragePlacementCandidate{}}
	best := -1
	score := -1
	orgRegion := ""
	for _, p := range policies {
		if p.StoragePreferredRegion != "" {
			orgRegion = p.StoragePreferredRegion
		}
	}
	for _, p := range pools {
		c := api.StoragePlacementCandidate{Pool: p}
		if !p.Enabled {
			c.Reasons = append(c.Reasons, "pool is disabled")
		}
		c.Reasons = append(c.Reasons, Satisfies(p, req.StorageRequirements)...)
		for _, rule := range policies {
			if len(rule.AllowedRegions) > 0 && !containsRegion(rule.AllowedRegions, p.Region) {
				c.Reasons = append(c.Reasons, rule.Scope+": outside policy regions")
			}
			if rule.Storage != nil {
				for _, why := range Satisfies(p, *rule.Storage) {
					c.Reasons = append(c.Reasons, rule.Scope+": "+why)
				}
			}
		}
		// Compute is already filtered and ranked by sandbox placement. Prefer
		// the best-ranked compatible pair when storage affinity is requested.
		index := 0
		if len(compute) != 0 && req.CoLocation != "" {
			for n, target := range compute {
				if target.Region != "" && strings.EqualFold(target.Region, StorageRegion(p)) {
					index = n
					break
				}
			}
		}
		candidateScore := 0
		if len(compute) > 0 {
			target := compute[index]
			c.ComputePool, c.ComputeRegion = target.Pool, target.Region
			if target.Region != "" {
				cross := !strings.EqualFold(target.Region, StorageRegion(p))
				c.CrossRegion = &cross
				if !cross && req.CoLocation != "" {
					candidateScore += 4
				}
			}
		}
		if (req.Compute != nil || req.ComputePool != "") && len(compute) == 0 {
			c.Reasons = append(c.Reasons, "no eligible execution pool")
		}
		if req.CoLocation == "require" && (c.CrossRegion == nil || *c.CrossRegion) {
			c.Reasons = append(c.Reasons, "compute co-location is required")
		}
		if orgRegion != "" && strings.EqualFold(p.Region, orgRegion) {
			candidateScore++
		}
		if req.UserRegion != "" && strings.EqualFold(p.Region, req.UserRegion) {
			candidateScore += 2
		}
		c.Eligible = len(c.Reasons) == 0
		if c.Eligible && candidateScore > score {
			best, score = len(out.Candidates), candidateScore
		}
		out.Candidates = append(out.Candidates, c)
	}
	if best >= 0 {
		out.Selected = &out.Candidates[best]
	}
	return out
}

func containsRegion(regions []string, want string) bool {
	return slices.ContainsFunc(regions, func(region string) bool { return strings.EqualFold(region, want) })
}
