package cloudadmin

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
)

var (
	awsAccount = regexp.MustCompile(`^[0-9]{12}$`)
	awsRegion  = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]{1,2}$`)
)

// awsTagFilters are queried separately because the tagging API joins the
// filters of one request with AND.
var awsTagFilters = []string{
	"Key=" + ownershipKey + ",Values=differently",
	"Key=" + installationKey,
	"Key=dly-installation",
}

// awsAccountScope is the account of the AWS CLI's active credentials. The CLI
// has no list of accounts a sign-in can reach the way az and gcloud do.
func (m *Manager) awsAccountScope(ctx context.Context) ([]string, error) {
	var id struct{ Account string }
	if err := m.read(ctx, &id, "aws", "sts", "get-caller-identity", "--output", "json", "--no-cli-pager"); err != nil {
		return nil, err
	}
	if !awsAccount.MatchString(id.Account) {
		return nil, errors.New("the AWS CLI did not return an account ID")
	}
	return []string{id.Account}, nil
}

// awsResources lists the tagged resources of one account in every region the
// account has enabled. The tagging API returns global resources such as IAM
// roles and CloudFront distributions from us-east-1, so they are deduplicated
// by ARN. It reports no lifecycle state.
func (m *Manager) awsResources(ctx context.Context, account string) ([]Resource, error) {
	if !awsAccount.MatchString(account) {
		return nil, errors.New("Invalid account ID.")
	}
	var regions []string
	if err := m.read(ctx, &regions, "aws", "ec2", "describe-regions", "--query", "Regions[].RegionName", "--output", "json", "--no-cli-pager"); err != nil || len(regions) == 0 {
		return nil, errors.New("Could not list enabled regions. Set a default region with aws configure and allow ec2:DescribeRegions.")
	}
	var (
		mu     sync.Mutex
		wg     sync.WaitGroup
		out    []Resource
		failed []string
		seen   = map[string]bool{}
		slots  = make(chan struct{}, 4)
	)
	for _, region := range regions {
		if !awsRegion.MatchString(region) {
			continue
		}
		slots <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			var found []Resource
			ok := true
			for _, filter := range awsTagFilters {
				var page struct {
					ResourceTagMappingList []struct {
						ResourceARN string
						Tags        []struct{ Key, Value string }
					}
				}
				if err := m.read(ctx, &page, "aws", "resourcegroupstaggingapi", "get-resources", "--region", region, "--tag-filters", filter, "--output", "json", "--no-cli-pager"); err != nil {
					ok = false
					continue
				}
				for _, item := range page.ResourceTagMappingList {
					tags := make(map[string]string, len(item.Tags))
					for _, t := range item.Tags {
						tags[t.Key] = t.Value
					}
					r, valid := awsResource(item.ResourceARN, tags)
					if !valid {
						continue
					}
					if evidence, installation := ownership(r); evidence != "" {
						found = append(found, Resource{ResourceSpec: ResourceSpec{"AWS", account, r.ID, r.Type, r.Location, installation, ""}, Name: r.Name, Evidence: evidence})
					}
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if !ok {
				failed = append(failed, region)
			}
			for _, r := range found {
				if !seen[r.ID] {
					seen[r.ID] = true
					out = append(out, r)
				}
			}
		}()
	}
	wg.Wait()
	if len(failed) > 0 {
		sort.Strings(failed)
		return out, fmt.Errorf("Tag scan incomplete in %d region(s): %s. Check tag:GetResources access.", len(failed), strings.Join(failed, ", "))
	}
	return out, nil
}

// awsResource reads the type, region and name from an ARN:
// arn:partition:service:region:account:resource, where resource is
// type/name, type:name or name.
func awsResource(arn string, tags map[string]string) (rawResource, bool) {
	parts := strings.SplitN(arn, ":", 6)
	if len(parts) != 6 || parts[0] != "arn" || parts[2] == "" || parts[5] == "" {
		return rawResource{}, false
	}
	kind, name := parts[2], parts[5]
	if i := strings.IndexAny(name, "/:"); i > 0 {
		kind += ":" + name[:i]
		name = name[i+1:]
	}
	if i := strings.LastIndexByte(name, '/'); i >= 0 && i < len(name)-1 {
		name = name[i+1:]
	}
	if tags["Name"] != "" {
		name = tags["Name"]
	}
	location := parts[3]
	if location == "" {
		location = "global"
	}
	return rawResource{ID: arn, Name: name, Type: kind, Location: location, Tags: tags}, true
}
