package cloudadmin

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

const subscription = "11111111-1111-1111-1111-111111111111"

func TestPublishReportsEachDestinationAndPreservesValue(t *testing.T) {
	value := "  first\r\nsecond\n"
	m := New()
	m.run = func(_ context.Context, name string, args ...string) (string, error) {
		if strings.Contains(strings.Join(args, " "), value) {
			t.Fatal("value in arguments")
		}
		if name == "az" && args[0] == "keyvault" {
			return "https://test-vault.vault.azure.net/", nil
		}
		return "token", nil
	}
	calls := 0
	m.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		calls++
		b, _ := io.ReadAll(r.Body)
		var data map[string]any
		json.Unmarshal(b, &data)
		status, body := 200, "{}"
		if r.URL.Host == "test-vault.vault.azure.net" {
			if data["value"] != value {
				t.Fatal("Azure value changed")
			}
			body = `{"id":"https://test-vault.vault.azure.net/secrets/my-key/11111111111111111111111111111111","value":"never return this"}`
		} else {
			if data["payload"].(map[string]any)["data"] != base64.StdEncoding.EncodeToString([]byte(value)) {
				t.Fatal("GCP value changed")
			}
			status, body = 403, "never return this"
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
	})
	r := PublishRequest{Name: "my-key", Value: value, Subscription: subscription, Vault: "test-vault", Project: "test-project"}
	got, err := m.Publish(t.Context(), r)
	if err != nil || len(got) != 2 || got[0].Status != "Saved" || got[1].Status != "Failed" || calls != 2 {
		t.Fatalf("got %+v, %v", got, err)
	}
	out, _ := json.Marshal(got)
	if strings.Contains(string(out), "never return") {
		t.Fatal("response leaked provider body")
	}
	r.Project = "--bad"
	if _, err = m.Publish(t.Context(), r); err == nil || calls != 2 {
		t.Fatal("partial write before validation")
	}
}

func TestGoogleCreationAndUnconfirmedWrite(t *testing.T) {
	for _, creation := range []int{201, 409} {
		ctx := t.Context()
		m := New()
		m.run = func(context.Context, string, ...string) (string, error) { return "test-token", nil }
		count := 0
		m.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
			count++
			code := 404
			switch count {
			case 1, 3:
				if !strings.HasSuffix(r.URL.Path, ":addVersion") {
					t.Fatal(r.URL)
				}
				if count == 3 {
					code = 503
				}
			case 2:
				if r.URL.Query().Get("secretId") != "key" {
					t.Fatal(r.URL)
				}
				var create struct{ Labels map[string]string }
				json.NewDecoder(r.Body).Decode(&create)
				if create.Labels["managed-by"] != "differently" {
					t.Fatal(create)
				}
				code = creation
			default:
				t.Fatal("unexpected retry")
			}
			return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader("{}"))}, nil
		})
		receipts, err := m.Publish(ctx, PublishRequest{Name: "key", Value: "fixture", Project: "test-project"})
		if err != nil || count != 3 || receipts[0].Status != "Unconfirmed" {
			t.Fatal(receipts, err)
		}
	}
}

func TestAzureWritesOnlyToVerifiedVaultEndpoint(t *testing.T) {
	m := New()
	m.run = func(context.Context, string, ...string) (string, error) {
		return "https://other-vault.vault.azure.net/", nil
	}
	m.client.Transport = transport(func(*http.Request) (*http.Response, error) { t.Fatal("unexpected network request"); return nil, nil })
	receipts, err := m.Publish(t.Context(), PublishRequest{Name: "api-key", Value: "fixture", Subscription: subscription, Vault: "team-vault"})
	if err != nil || len(receipts) != 1 || receipts[0].Status != "Failed" {
		t.Fatal(receipts, err)
	}
}
