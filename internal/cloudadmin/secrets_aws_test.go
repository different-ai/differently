package cloudadmin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
)

func awsFixture(t *testing.T, value, account string) *Manager {
	m := New()
	m.awsBaseURL = "https://secretsmanager.test"
	m.run = func(_ context.Context, cli string, args ...string) (string, error) {
		if strings.Contains(strings.Join(args, " "), value) {
			t.Fatal("value in arguments")
		}
		switch strings.Join(args[:2], " ") {
		case "sts get-caller-identity":
			return `{"Account":"` + account + `"}`, nil
		case "configure export-credentials":
			return `{"Version":1,"AccessKeyId":"AKIDEXAMPLE","SecretAccessKey":"fixture-secret","SessionToken":"fixture-session"}`, nil
		}
		return "", errors.New("unexpected " + cli)
	}
	return m
}

func TestAWSCreatesMissingSecretWithOneToken(t *testing.T) {
	value := "line one\nline two\n"
	m := awsFixture(t, value, awsTestAccount)
	var targets, tokens []string
	m.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/") || !strings.Contains(r.Header.Get("Authorization"), "/eu-west-1/secretsmanager/aws4_request") || r.Header.Get("X-Amz-Security-Token") != "fixture-session" {
			t.Fatalf("unsigned request: %v", r.Header)
		}
		var body struct {
			SecretString, ClientRequestToken string
			Tags                             []struct{ Key, Value string }
		}
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &body)
		if body.SecretString != value {
			t.Fatal("value changed")
		}
		target := r.Header.Get("X-Amz-Target")
		targets, tokens = append(targets, target), append(tokens, body.ClientRequestToken)
		if target == "secretsmanager.PutSecretValue" {
			return &http.Response{StatusCode: 400, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"__type":"ResourceNotFoundException","message":"never return this"}`))}, nil
		}
		if len(body.Tags) != 1 || body.Tags[0].Key != "managed-by" || body.Tags[0].Value != "differently" {
			t.Fatal("created secret is not marked", body.Tags)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"ARN":"arn","VersionId":"EXAMPLE1-90ab-cdef-fedc-ba987EXAMPLE"}`))}, nil
	})
	receipts, err := m.Publish(t.Context(), PublishRequest{Name: "team/api-key", Value: value, AWSAccount: awsTestAccount, AWSRegion: "eu-west-1"})
	if err != nil || len(receipts) != 1 || receipts[0].Status != "Saved" || receipts[0].Version != "EXAMPLE1-90ab-cdef-fedc-ba987EXAMPLE" || receipts[0].Target != awsTestAccount+"/eu-west-1" {
		t.Fatal(receipts, err)
	}
	if strings.Join(targets, ",") != "secretsmanager.PutSecretValue,secretsmanager.CreateSecret" || tokens[0] == "" || tokens[0] != tokens[1] {
		t.Fatal(targets, tokens)
	}
	out, _ := json.Marshal(receipts)
	if strings.Contains(string(out), "never return") {
		t.Fatal("receipt leaked provider body")
	}
}

func TestAWSRefusesAnotherAccountAndReportsAmbiguity(t *testing.T) {
	m := awsFixture(t, "fixture", "999999999999")
	m.client.Transport = transport(func(*http.Request) (*http.Response, error) { t.Fatal("unexpected network request"); return nil, nil })
	receipts, err := m.Publish(t.Context(), PublishRequest{Name: "api-key", Value: "fixture", AWSAccount: awsTestAccount, AWSRegion: "us-east-1"})
	if err != nil || receipts[0].Status != "Failed" {
		t.Fatal(receipts, err)
	}

	m = awsFixture(t, "fixture", awsTestAccount)
	m.client.Transport = transport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 503, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("{}"))}, nil
	})
	receipts, err = m.Publish(t.Context(), PublishRequest{Name: "api-key", Value: "fixture", AWSAccount: awsTestAccount, AWSRegion: "us-east-1"})
	if err != nil || receipts[0].Status != "Unconfirmed" {
		t.Fatal(receipts, err)
	}
}

func TestAWSDestinationValidation(t *testing.T) {
	m := New()
	m.run = func(context.Context, string, ...string) (string, error) {
		t.Fatal("ran a command before validation")
		return "", nil
	}
	for _, r := range []PublishRequest{
		{Name: "key", Value: "v", AWSAccount: awsTestAccount},
		{Name: "key", Value: "v", AWSAccount: "12345", AWSRegion: "us-east-1"},
		{Name: "key", Value: "v", AWSAccount: awsTestAccount, AWSRegion: "US East"},
		{Name: "bad name!", Value: "v", AWSAccount: awsTestAccount, AWSRegion: "us-east-1"},
	} {
		if _, err := m.Publish(t.Context(), r); err == nil {
			t.Errorf("accepted %+v", r)
		}
	}
	m.client.Transport = transport(func(*http.Request) (*http.Response, error) { t.Fatal("request to an unchecked host"); return nil, nil })
	if code, _, _ := m.awsCall(t.Context(), aws.Credentials{AccessKeyID: "a", SecretAccessKey: "b"}, "attacker.example#", "PutSecretValue", map[string]any{}); code != 0 {
		t.Fatal("unchecked region reached the network")
	}
	if awsEndpoint("cn-north-1") != "https://secretsmanager.cn-north-1.amazonaws.com.cn" || awsEndpoint("us-gov-west-1") != "https://secretsmanager.us-gov-west-1.amazonaws.com" {
		t.Fatal("partition endpoints")
	}
}
