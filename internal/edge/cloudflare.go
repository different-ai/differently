package edge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"regexp"
	"slices"
	"strings"
)

const cfAPI = "https://api.cloudflare.com/client/v4/accounts/"

type workerBinding struct {
	Type   string `json:"type"`
	Name   string `json:"name"`
	Class  string `json:"class_name"`
	Script string `json:"script_name,omitempty"`
}

type workerSettings struct {
	Tags     []string        `json:"tags"`
	Date     string          `json:"compatibility_date"`
	Bindings []workerBinding `json:"bindings"`
}

var domainLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// Cloudflare returns an envelope even on a successful write. Only the
// documented missing-script error permits creating a Worker.
func (r *Resource) cf(ctx context.Context, method, url, contentType string, body io.Reader, headers http.Header, out any) error {
	resp, err := r.request(ctx, method, url, contentType, body, headers)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var reply struct {
		Success bool
		Result  json.RawMessage
		Errors  []struct{ Code int }
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&reply)
	if err != nil {
		return fmt.Errorf("Cloudflare HTTP %d: invalid response", resp.StatusCode)
	}
	if !reply.Success || resp.StatusCode/100 != 2 {
		code := 0
		if len(reply.Errors) != 0 {
			code = reply.Errors[0].Code
		}
		if resp.StatusCode == http.StatusNotFound && code == 10007 {
			return errWorkerMissing
		}
		return fmt.Errorf("Cloudflare HTTP %d, error %d", resp.StatusCode, code)
	}
	if out != nil {
		if len(reply.Result) == 0 || string(reply.Result) == "null" {
			return errors.New("Cloudflare returned an empty result")
		}
		return json.Unmarshal(reply.Result, out)
	}
	return nil
}

var errWorkerMissing = errors.New("Cloudflare Worker does not exist")

func (r *Resource) worker(ctx context.Context, apply bool) (Status, error) {
	c := r.settings.Cloudflare
	name := r.resourceName(c.AccountID)
	base := cfAPI + c.AccountID + "/workers"
	script := base + "/scripts/" + name
	var sub struct{ Subdomain string }
	if err := r.cf(ctx, "GET", base+"/subdomain", "", nil, nil, &sub); err != nil {
		return Status{}, fmt.Errorf("read the account's workers.dev subdomain: %w", err)
	}
	if !domainLabel.MatchString(sub.Subdomain) {
		return Status{}, errors.New("register a workers.dev subdomain in the Cloudflare account before applying")
	}
	endpoint := "https://" + name + "." + sub.Subdomain + ".workers.dev"
	owner := "differently:" + name
	st := Status{Target: "Cloudflare Worker " + name + " in account " + c.AccountID}
	if obj := c.DurableObject; obj != nil {
		st.Target += " with SQLite Durable Object " + obj.Binding + " (" + obj.ClassName + ")"
	}
	var settings workerSettings
	err := r.cf(ctx, "GET", script+"/settings", "", nil, nil, &settings)
	missing := errors.Is(err, errWorkerMissing)
	if err != nil && !missing {
		return st, fmt.Errorf("read Worker settings: %w", err)
	}
	if !missing && !slices.Contains(settings.Tags, owner) {
		return st, fmt.Errorf("Worker %s exists without this stack's ownership tag", name)
	}
	// A binding added outside the setup file may be a credential or refer
	// to persistent data. A script upload would replace its bindings.
	for _, b := range settings.Bindings {
		obj := c.DurableObject
		if obj == nil || b.Type != "durable_object_namespace" || b.Name != obj.Binding || b.Class != obj.ClassName || (b.Script != "" && b.Script != name) {
			return st, fmt.Errorf("Worker %s has a different binding; changing or removing an existing binding requires an operator migration", name)
		}
	}
	addClass := c.DurableObject != nil && len(settings.Bindings) == 0
	upload := missing || addClass || settings.Date != c.CompatibilityDate
	var etag string
	if !missing {
		same, tag, err := r.sameWorkerModule(ctx, script)
		if err != nil {
			return st, err
		}
		etag = tag
		upload = upload || !same
	}
	var route struct{ Enabled *bool }
	readRoute := func() error {
		if err := r.cf(ctx, "GET", script+"/subdomain", "", nil, nil, &route); err != nil {
			return fmt.Errorf("read workers.dev route: %w", err)
		}
		if route.Enabled == nil {
			return errors.New("Cloudflare returned no workers.dev route status")
		}
		return nil
	}
	if !missing {
		if err := readRoute(); err != nil {
			return st, err
		}
	}
	if upload {
		action := "update"
		if missing {
			action = "create"
		}
		st.Change = action + " Worker from " + c.Source + " (" + digest(r.source)[:12] + ")"
		if addClass {
			st.Change += ", create SQLite class " + c.DurableObject.ClassName
		}
	}
	if route.Enabled == nil || !*route.Enabled {
		if st.Change != "" {
			st.Change += ", "
		}
		st.Change += "enable " + endpoint
	}
	if st.Change == "" {
		st.URL = endpoint
	}
	if !apply || st.Change == "" {
		return st, nil
	}
	if upload {
		if err := r.uploadWorker(ctx, script, owner, settings.Tags, missing, etag, addClass); err != nil {
			return st, fmt.Errorf("upload %s: %w", name, err)
		}
	}
	if route.Enabled == nil || !*route.Enabled {
		if err := r.cf(ctx, "POST", script+"/subdomain", "application/json", strings.NewReader(`{"enabled":true}`), nil, nil); err != nil {
			return st, fmt.Errorf("enable workers.dev for %s: %w", name, err)
		}
	}
	st.URL = endpoint
	return st, nil
}

// The content API returns a multipart body for an ES module Worker.
func (r *Resource) sameWorkerModule(ctx context.Context, script string) (bool, string, error) {
	resp, err := r.request(ctx, "GET", script+"/content/v2", "", nil, nil)
	if err != nil {
		return false, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, "", fmt.Errorf("read Worker module: Cloudflare HTTP %d", resp.StatusCode)
	}
	kind, params, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || !strings.HasPrefix(kind, "multipart/") || params["boundary"] == "" {
		return false, "", errors.New("expected Cloudflare to return a multipart ES module Worker")
	}
	parts := multipart.NewReader(resp.Body, params["boundary"])
	found, same := false, false
	for {
		part, err := parts.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return false, "", errors.New("could not read Cloudflare's Worker modules")
		}
		if part.FormName() != "worker.mjs" || found {
			return false, "", errors.New("Worker contains an unexpected module; inspect its source before applying")
		}
		b, err := io.ReadAll(io.LimitReader(part, maxSource+1))
		if err != nil {
			return false, "", err
		}
		found = true
		same = bytes.Equal(b, r.source)
	}
	if !found {
		return false, "", errors.New("Cloudflare returned no Worker module")
	}
	return same, resp.Header.Get("ETag"), nil
}

func (r *Resource) uploadWorker(ctx context.Context, script, owner string, tags []string, missing bool, etag string, addClass bool) error {
	c := r.settings.Cloudflare
	if !slices.Contains(tags, owner) {
		tags = append(tags, owner)
	}
	meta := map[string]any{"main_module": "worker.mjs", "compatibility_date": c.CompatibilityDate, "tags": tags}
	if obj := c.DurableObject; obj != nil {
		meta["bindings"] = []workerBinding{{Type: "durable_object_namespace", Name: obj.Binding, Class: obj.ClassName}}
		if addClass {
			meta["migrations"] = map[string]any{"new_tag": "differently-v1", "new_sqlite_classes": []string{obj.ClassName}}
		}
	}
	metadata, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	for _, part := range []struct {
		name, kind string
		content    io.Reader
	}{
		{"metadata", "application/json", bytes.NewReader(metadata)}, {"worker.mjs", "application/javascript+module", bytes.NewReader(r.source)},
	} {
		h := textproto.MIMEHeader{}
		h.Set("Content-Disposition", mime.FormatMediaType("form-data", map[string]string{"name": part.name, "filename": part.name}))
		h.Set("Content-Type", part.kind)
		w, err := form.CreatePart(h)
		if err != nil {
			return err
		}
		if _, err := io.Copy(w, part.content); err != nil {
			return err
		}
	}
	if err := form.Close(); err != nil {
		return err
	}
	h := http.Header{}
	if missing {
		h.Set("If-None-Match", "*")
	} else if etag != "" {
		h.Set("If-Match", etag)
	}
	return r.cf(ctx, "PUT", script, form.FormDataContentType(), &body, h, nil)
}
