package cloudadmin

import (
	"context"
	"errors"
	"strings"
	"testing"
)

const awsTestAccount = "123456789012"

func TestAWSInventoryAcrossRegions(t *testing.T) {
	m := New()
	m.run = func(_ context.Context, cli string, args ...string) (string, error) {
		if cli != "aws" {
			return "", errors.New("signed out")
		}
		command := strings.Join(args, " ")
		switch {
		case strings.HasPrefix(command, "sts get-caller-identity"):
			return `{"Account":"` + awsTestAccount + `","Arn":"arn:aws:iam::123456789012:user/operator"}`, nil
		case strings.HasPrefix(command, "ec2 describe-regions"):
			return `["us-east-1","eu-west-1","ap-south-1","bad region"]`, nil
		case strings.HasPrefix(command, "resourcegroupstaggingapi get-resources"):
			region, filter := args[3], args[5]
			switch {
			case region == "ap-south-1":
				return "", errors.New("AccessDenied private diagnostic")
			case region == "us-east-1" && filter == "Key=managed-by,Values=differently":
				return `{"ResourceTagMappingList":[
					{"ResourceARN":"arn:aws:ec2:us-east-1:123456789012:instance/i-0abc","Tags":[{"Key":"managed-by","Value":"differently"},{"Key":"Name","Value":"control"}]},
					{"ResourceARN":"arn:aws:iam::123456789012:role/differently-server","Tags":[{"Key":"managed-by","Value":"differently"}]},
					{"ResourceARN":"not-an-arn","Tags":[{"Key":"managed-by","Value":"differently"}]}]}`, nil
			case region == "eu-west-1" && filter == "Key=managed-by,Values=differently":
				// The tagging API repeats global resources in other regions.
				return `{"ResourceTagMappingList":[{"ResourceARN":"arn:aws:iam::123456789012:role/differently-server","Tags":[{"Key":"managed-by","Value":"differently"}]}]}`, nil
			case region == "eu-west-1" && filter == "Key=differently-installation":
				return `{"ResourceTagMappingList":[{"ResourceARN":"arn:aws:secretsmanager:eu-west-1:123456789012:secret:sandbox-api-key-AbC123","Tags":[{"Key":"differently-installation","Value":"sandbox-eu"}]},
					{"ResourceARN":"arn:aws:s3:::differently-workspaces","Tags":[{"Key":"differently-installation","Value":"sandbox-eu"}]}]}`, nil
			}
			return `{"ResourceTagMappingList":[]}`, nil
		}
		t.Fatalf("unexpected aws %s", command)
		return "", nil
	}
	i := m.Scan(t.Context())
	byID := map[string]Resource{}
	for _, r := range i.Resources {
		byID[r.ID] = r
	}
	if len(i.Resources) != 4 {
		t.Fatalf("resources %+v", i.Resources)
	}
	if r := byID["arn:aws:ec2:us-east-1:123456789012:instance/i-0abc"]; r.Name != "control" || r.Kind != "ec2:instance" || r.Region != "us-east-1" || r.Scope != awsTestAccount {
		t.Fatalf("instance %+v", r)
	}
	if r := byID["arn:aws:iam::123456789012:role/differently-server"]; r.Region != "global" || r.Kind != "iam:role" || r.Name != "differently-server" {
		t.Fatalf("role %+v", r)
	}
	if r := byID["arn:aws:secretsmanager:eu-west-1:123456789012:secret:sandbox-api-key-AbC123"]; r.Installation != "sandbox-eu" || r.Kind != "secretsmanager:secret" {
		t.Fatalf("secret %+v", r)
	}
	if r := byID["arn:aws:s3:::differently-workspaces"]; r.Kind != "s3" || r.Name != "differently-workspaces" {
		t.Fatalf("bucket %+v", r)
	}
	var aws Coverage
	for _, c := range i.Coverage {
		if c.Provider == "AWS" {
			aws = c
		}
	}
	if aws.Scope != awsTestAccount || !strings.Contains(aws.Problem, "ap-south-1") || strings.Contains(aws.Problem, "private") {
		t.Fatalf("coverage %+v", i.Coverage)
	}
	d := i.Definition()
	if diff, err := d.Compare(i); err != nil || len(diff) != 0 {
		t.Fatal(diff, err)
	}
}

func TestAWSInventoryWithoutRegions(t *testing.T) {
	m := New()
	m.run = func(_ context.Context, _ string, args ...string) (string, error) {
		if args[0] == "ec2" {
			return "", errors.New("You must specify a region")
		}
		return "", errors.New("unexpected")
	}
	if _, err := m.awsResources(t.Context(), awsTestAccount); err == nil || !strings.Contains(err.Error(), "aws configure") {
		t.Fatal(err)
	}
	if _, err := m.awsResources(t.Context(), "12"); err == nil {
		t.Fatal("accepted an invalid account")
	}
}
