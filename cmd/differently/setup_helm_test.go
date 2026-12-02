package main

import (
	"net/http"
	"strings"
	"testing"
)

const helmValuesExample = `dataClaim: durable
template: web
pools:
- name: azure
  region: eastus
  apiURL: http://runtime.sandbox.svc/v1
  secretName: runtime-key
  secretKey: api-key
  image: example.test/python:3
  signedURLs: true
  egressAllow: [example.test]
`

func TestHelmValues(t *testing.T) {
	values, err := helmValues(strings.NewReader(helmValuesExample))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"driver: sqlite", "external: never", "secretKeyRef:", "runtime-key", "azure: example.test/python:3", "egress: allowlist", "ports: signed"} {
		if !strings.Contains(string(values), want) {
			t.Errorf("output missing %q:\n%s", want, values)
		}
	}
	for _, invalid := range []string{
		helmValuesExample + "apiKey: secret-value\n",
		strings.Replace(helmValuesExample, "runtime.sandbox.svc", "operator:secret-value@runtime.sandbox.svc", 1),
		strings.Replace(helmValuesExample, "runtime.sandbox.svc", "runtime.example.test", 1),
		strings.Replace(helmValuesExample, "runtime.sandbox.svc", "runtime.svc", 1),
		strings.Replace(helmValuesExample, "[example.test]", "[example..test]", 1),
		strings.Replace(helmValuesExample, "signedURLs: true", "portOverTunnel: true", 1),
	} {
		got, err := helmValues(strings.NewReader(invalid))
		if err == nil || got != nil || strings.Contains(err.Error(), "secret-value") {
			t.Fatal("invalid setup must fail without echoing inline credentials")
		}
	}
}

func TestLocalConsoleDownloadsHelmValues(t *testing.T) {
	a, base := startLocalConsole(t, settings{})
	endpoint := base + "/local/setup/helm-values"
	if status, _ := body(t)(http.Post(endpoint, "application/yaml", strings.NewReader(helmValuesExample))); status != http.StatusForbidden {
		t.Fatalf("unsigned download returned %d", status)
	}
	client := signedIn(t, a, base)
	req, err := http.NewRequest("POST", endpoint, strings.NewReader(helmValuesExample))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/yaml")
	req.Header.Set("Origin", base)
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	status, values := body(t)(res, nil)
	want, err := helmValues(strings.NewReader(helmValuesExample))
	if err != nil {
		t.Fatal(err)
	}
	if status != http.StatusOK || res.Header.Get("Content-Disposition") != `attachment; filename="differently-values.yaml"` || values != string(want) {
		t.Fatalf("download returned %d and %q", status, values)
	}
}
