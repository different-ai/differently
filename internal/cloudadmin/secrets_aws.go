package cloudadmin

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
)

var (
	awsSecretName = regexp.MustCompile(`^[A-Za-z0-9/_+=.@-]{1,512}$`)
	awsVersionID  = regexp.MustCompile(`^[A-Za-z0-9-]{32,64}$`)
)

// awsEndpoint is the Secrets Manager endpoint for a region. Only the
// commercial, GovCloud and China partitions are recognized.
func awsEndpoint(region string) string {
	if strings.HasPrefix(region, "cn-") {
		return "https://secretsmanager." + region + ".amazonaws.com.cn"
	}
	return "https://secretsmanager." + region + ".amazonaws.com"
}

// awsSecret writes a version through the Secrets Manager API, signed with the
// AWS CLI's current credentials. The value never appears in a command line.
// A missing secret is created with the ownership tag; an existing secret keeps
// its metadata. The same client request token makes the create and the write
// one idempotent operation on AWS's side.
func (m *Manager) awsSecret(ctx context.Context, r PublishRequest) Receipt {
	target := r.AWSAccount + "/" + r.AWSRegion
	var id struct{ Account string }
	if err := m.read(ctx, &id, "aws", "sts", "get-caller-identity", "--output", "json", "--no-cli-pager"); err != nil || id.Account != r.AWSAccount {
		return Receipt{Target: target, Status: "Failed", Message: "Could not verify that the AWS CLI is signed in to this account. Check aws configure or aws sso login."}
	}
	var creds struct{ AccessKeyID, SecretAccessKey, SessionToken string }
	raw, err := m.run(ctx, "aws", "configure", "export-credentials", "--format", "process", "--no-cli-pager")
	if err != nil || json.Unmarshal([]byte(raw), &creds) != nil || creds.AccessKeyID == "" || creds.SecretAccessKey == "" {
		return Receipt{Target: target, Status: "Failed", Message: "Could not obtain credentials from the AWS CLI. Version 2.9 or later is needed."}
	}
	token, err := requestToken()
	if err != nil {
		return Receipt{Target: target, Status: "Failed", Message: "Could not create a request token."}
	}
	signing := aws.Credentials{AccessKeyID: creds.AccessKeyID, SecretAccessKey: creds.SecretAccessKey, SessionToken: creds.SessionToken}
	put := map[string]any{"SecretId": r.Name, "SecretString": r.Value, "ClientRequestToken": token}
	code, kind, version := m.awsCall(ctx, signing, r.AWSRegion, "PutSecretValue", put)
	if kind != "ResourceNotFoundException" {
		return writeReceipt(target, code, version)
	}
	create := map[string]any{"Name": r.Name, "SecretString": r.Value, "ClientRequestToken": token,
		"Tags": []map[string]string{{"Key": ownershipKey, "Value": "differently"}}}
	code, kind, version = m.awsCall(ctx, signing, r.AWSRegion, "CreateSecret", create)
	if kind == "ResourceExistsException" {
		code, _, version = m.awsCall(ctx, signing, r.AWSRegion, "PutSecretValue", put)
		return writeReceipt(target, code, version)
	}
	result := writeReceipt(target, code, version)
	if result.Status == "Saved" {
		result.Message = "Secret created."
	}
	return result
}

// awsCall sends one AWS JSON 1.1 request. It returns the HTTP status, the
// error type AWS named and a version ID; never a response body.
func (m *Manager) awsCall(ctx context.Context, creds aws.Credentials, region, operation string, payload any) (int, string, string) {
	body, err := json.Marshal(payload)
	if err != nil {
		return 0, "", ""
	}
	// The region becomes part of the host name, so only an AWS region
	// spelling may reach it, whoever called.
	if !awsRegion.MatchString(region) {
		return 0, "", ""
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.awsEndpoint(region), bytes.NewReader(body))
	if err != nil {
		return 0, "", ""
	}
	req.Header.Set("Content-Type", "application/x-amz-json-1.1")
	req.Header.Set("X-Amz-Target", "secretsmanager."+operation)
	sum := sha256.Sum256(body)
	if err := v4.NewSigner().SignHTTP(ctx, creds, req, hex.EncodeToString(sum[:]), "secretsmanager", region, time.Now()); err != nil {
		return 0, "", ""
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return 0, "", ""
	}
	defer resp.Body.Close()
	var meta struct {
		Type      string `json:"__type"`
		VersionID string `json:"VersionId"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&meta)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		kind := resp.Header.Get("X-Amzn-ErrorType")
		if kind == "" {
			kind = meta.Type
		}
		// Types may carry a namespace prefix and a ":" suffix with a URL.
		if i := strings.LastIndexByte(kind, '#'); i >= 0 {
			kind = kind[i+1:]
		}
		kind, _, _ = strings.Cut(kind, ":")
		return resp.StatusCode, kind, ""
	}
	if !awsVersionID.MatchString(meta.VersionID) {
		meta.VersionID = ""
	}
	return resp.StatusCode, "", meta.VersionID
}

func (m *Manager) awsEndpoint(region string) string {
	if m.awsBaseURL != "" {
		return m.awsBaseURL
	}
	return awsEndpoint(region)
}

func requestToken() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:]), nil
}
