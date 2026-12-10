// Package cloudadmin uses the operator's local cloud CLI sessions.
package cloudadmin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

type Manager struct {
	run    func(context.Context, string, ...string) (string, error)
	client *http.Client
	// awsBaseURL replaces the Secrets Manager endpoint in tests.
	awsBaseURL string
}

func New() *Manager {
	return &Manager{run: func(ctx context.Context, name string, args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		b, err := exec.CommandContext(ctx, name, args...).Output()
		if err != nil {
			failed := &cliError{name: name}
			if exit, ok := err.(*exec.ExitError); ok {
				failed.stderr = strings.TrimSpace(string(exit.Stderr))
			}
			return "", failed
		}
		return strings.TrimSpace(string(b)), nil
	}, client: &http.Client{Timeout: 25 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// cliError is a failed CLI call. Its message names only the CLI; the cloud's
// own words stay in stderr for a caller that classifies them, such as the
// Google Cloud inventory, and are never part of a secret's receipt.
type cliError struct {
	name, stderr string
}

func (e *cliError) Error() string { return e.name + " command failed" }

// cliReason is what a failed CLI wrote to standard error, or "" when the
// failure did not come from the CLI itself.
func cliReason(err error) string {
	var failed *cliError
	if errors.As(err, &failed) {
		return failed.stderr
	}
	return ""
}

type PublishRequest struct {
	Name         string `json:"name"`
	Value        string `json:"value"`
	Subscription string `json:"subscription,omitempty"`
	Vault        string `json:"vault,omitempty"`
	Project      string `json:"project,omitempty"`
	AWSAccount   string `json:"awsAccount,omitempty"`
	AWSRegion    string `json:"awsRegion,omitempty"`
}

type Receipt struct {
	Target  string `json:"target"`
	Status  string `json:"status"`
	Version string `json:"version,omitempty"`
	Message string `json:"message,omitempty"`
}

var (
	subscriptionID = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	projectID      = regexp.MustCompile(`^([a-z][a-z0-9-]{4,28}[a-z0-9]|[0-9]{1,20})$`)
	vaultName      = regexp.MustCompile(`(?i)^[a-z][a-z0-9-]{1,22}[a-z0-9]$`)
	azureName      = regexp.MustCompile(`^[A-Za-z0-9-]{1,127}$`)
	googleName     = regexp.MustCompile(`^[A-Za-z0-9_-]{1,255}$`)
	versionID      = regexp.MustCompile(`^[a-fA-F0-9]{1,64}$`)
)

const MaxSecretBytes = 64 << 10

func (r PublishRequest) validate() error {
	if r.Subscription == "" && r.Vault == "" && r.Project == "" && r.AWSAccount == "" && r.AWSRegion == "" {
		return errors.New("select a cloud destination")
	}
	if len(r.Value) == 0 || len(r.Value) > MaxSecretBytes || !utf8.ValidString(r.Value) {
		return errors.New("enter a UTF-8 text value of 1 to 65536 bytes")
	}
	if r.Subscription != "" || r.Vault != "" {
		if !subscriptionID.MatchString(r.Subscription) || !vaultName.MatchString(r.Vault) || strings.Contains(r.Vault, "--") {
			return errors.New("enter an Azure subscription ID and Key Vault name")
		}
		if !azureName.MatchString(r.Name) || len(r.Value) > 25*1024 {
			return errors.New("Azure accepts a name of 1 to 127 letters, digits or hyphens and a value up to 25 KiB")
		}
	}
	if r.Project != "" && (!projectID.MatchString(r.Project) || !googleName.MatchString(r.Name)) {
		return errors.New("enter a Google Cloud project ID or number and a valid Secret Manager name")
	}
	if r.AWSAccount != "" || r.AWSRegion != "" {
		if !awsAccount.MatchString(r.AWSAccount) || !awsRegion.MatchString(r.AWSRegion) {
			return errors.New("enter a 12-digit AWS account ID and a region such as us-east-1")
		}
		if !awsSecretName.MatchString(r.Name) {
			return errors.New("AWS Secrets Manager accepts a name of 1 to 512 letters, digits or /_+=.@- characters")
		}
	}
	return nil
}

// Publish validates every target before writing. Each write creates a version.
// An ambiguous write is reported separately so callers can check before retrying.
func (m *Manager) Publish(ctx context.Context, r PublishRequest) ([]Receipt, error) {
	if err := r.validate(); err != nil {
		return nil, err
	}
	var result []Receipt
	if r.Vault != "" {
		result = append(result, m.azureSecret(ctx, r))
	}
	if r.AWSAccount != "" {
		result = append(result, m.awsSecret(ctx, r))
	}
	if r.Project != "" {
		result = append(result, m.googleSecret(ctx, r))
	}
	return result, nil
}

func (m *Manager) azureSecret(ctx context.Context, r PublishRequest) Receipt {
	target := r.Subscription + "/" + r.Vault
	host := "https://" + strings.ToLower(r.Vault) + ".vault.azure.net"
	uri, err := m.run(ctx, "az", "keyvault", "show", "--subscription", r.Subscription, "--name", r.Vault, "--query", "properties.vaultUri", "-o", "tsv", "--only-show-errors")
	if err != nil || !strings.EqualFold(strings.TrimRight(uri, "/"), host) {
		return Receipt{Target: target, Status: "Failed", Message: "Could not verify the public Azure vault in this subscription. Check your az sign-in and vault read access."}
	}
	token, err := m.run(ctx, "az", "account", "get-access-token", "--subscription", r.Subscription, "--resource", "https://vault.azure.net", "--query", "accessToken", "-o", "tsv", "--only-show-errors")
	if err != nil || token == "" {
		return Receipt{Target: target, Status: "Failed", Message: "Could not obtain a Key Vault token from az."}
	}
	// The service address comes from Azure's vault lookup. Validation above
	// binds it to the requested vault and the public-cloud Key Vault domain.
	code, version := m.write(ctx, http.MethodPut, uri, "/secrets/"+r.Name, url.Values{"api-version": {"2025-07-01"}}, token, map[string]any{"value": r.Value, "tags": map[string]string{"managed-by": "differently"}})
	return writeReceipt(target, code, version)
}

func (m *Manager) googleSecret(ctx context.Context, r PublishRequest) Receipt {
	token, err := m.run(ctx, "gcloud", "auth", "print-access-token", "--project="+r.Project, "--quiet")
	if err != nil || token == "" {
		return Receipt{Target: r.Project, Status: "Failed", Message: "Could not obtain a Google Cloud token from gcloud."}
	}
	const endpoint = "https://secretmanager.googleapis.com"
	parent := "/v1/projects/" + r.Project + "/secrets"
	add := parent + "/" + r.Name + ":addVersion"
	payload := map[string]any{"payload": map[string][]byte{"data": []byte(r.Value)}}
	code, version := m.write(ctx, http.MethodPost, endpoint, add, nil, token, payload)
	if code != http.StatusNotFound {
		return writeReceipt(r.Project, code, version)
	}
	create := map[string]any{"replication": map[string]any{"automatic": struct{}{}}, "labels": map[string]string{"managed-by": "differently"}}
	code, _ = m.write(ctx, http.MethodPost, endpoint, parent, url.Values{"secretId": {r.Name}}, token, create)
	if (code < 200 || code >= 300) && code != http.StatusConflict {
		return writeReceipt(r.Project, code, "")
	}
	created := code != http.StatusConflict
	code, version = m.write(ctx, http.MethodPost, endpoint, add, nil, token, payload)
	result := writeReceipt(r.Project, code, version)
	if created && result.Status != "Saved" {
		result.Message = "Secret created. " + result.Message
	}
	return result
}

func writeReceipt(target string, code int, version string) Receipt {
	r := Receipt{Target: target, Status: "Saved", Version: version}
	switch {
	case code == 0 || code >= 500 || code == 408:
		r.Status, r.Message = "Unconfirmed", "Check the destination's version history before retrying."
	case code < 200 || code >= 300:
		r.Status, r.Message = "Failed", fmt.Sprintf("Provider returned HTTP %d. Check the destination and write permissions.", code)
	}
	return r
}

// A Key Vault success body includes the secret. Only extract a version ID;
// provider bodies and CLI diagnostics must never reach the UI or terminal.
func (m *Manager) write(ctx context.Context, method, endpoint, path string, query url.Values, token string, payload any) (int, string) {
	body, err := json.Marshal(payload)
	if err != nil {
		return 0, ""
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, ""
	}
	req.URL.Path = path
	req.URL.RawQuery = query.Encode()
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := m.client.Do(req)
	if err != nil {
		return 0, ""
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, ""
	}
	var meta struct{ ID, Name string }
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&meta) == nil {
		ref := meta.ID
		if ref == "" {
			ref = meta.Name
		}
		if i := strings.LastIndexByte(ref, '/'); i >= 0 && versionID.MatchString(ref[i+1:]) {
			return resp.StatusCode, ref[i+1:]
		}
	}
	return resp.StatusCode, ""
}
