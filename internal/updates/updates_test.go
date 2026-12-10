package updates

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/registry"
)

const chartRef = "oci://registry.example.com/charts/notes"

var now = time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

func digestOf(s string) string { return Digest([]byte(s)) }

func testFeed() Feed {
	return Feed{Feed: Schema, Chart: chartRef, Sequence: 5, Expires: now.Add(24 * time.Hour), Releases: []Release{
		{Version: "1.4.2", Digest: digestOf("a")},
		{Version: "1.5.0", Digest: digestOf("b")},
		{Version: "1.6.0", Channel: "beta", Digest: digestOf("c")},
		{Version: "2.0.0", Digest: digestOf("d")},
		{Version: "1.4.3", Digest: digestOf("e"), Yanked: true},
	}}
}

func signed(t *testing.T, f Feed, key ed25519.PrivateKey) []byte {
	t.Helper()
	payload, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	env, err := Sign(payload, key)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func newKey(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, pemKey, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	priv, err := ParsePrivateKey(pemKey)
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv
}

func TestKeysRoundTrip(t *testing.T) {
	pub, _ := newKey(t)
	got, err := ParseKey(FormatKey(pub))
	if err != nil || !got.Equal(pub) {
		t.Fatalf("round trip: %v", err)
	}
	if problems := chart.FeedProblems("https://x.example/feed.json", []string{FormatKey(pub)}); len(problems) > 0 {
		t.Fatalf("the chart package refuses a key this one writes: %v", problems)
	}
	for _, bad := range []string{"", "rsa:abc", "ed25519:", "ed25519:" + base64.StdEncoding.EncodeToString([]byte("short"))} {
		if _, err := ParseKey(bad); err == nil {
			t.Errorf("%q should be refused", bad)
		}
	}
}

func TestVerify(t *testing.T) {
	pub, priv := newKey(t)
	other, otherPriv := newKey(t)
	trust := Trust{Keys: []ed25519.PublicKey{pub}, Chart: chartRef, Sequence: 5, Now: now}

	f, err := Verify(signed(t, testFeed(), priv), trust)
	if err != nil || len(f.Releases) != 5 {
		t.Fatalf("a good feed: %v", err)
	}
	// A rotated key list: either key opens it.
	if _, err := Verify(signed(t, testFeed(), priv), Trust{Keys: []ed25519.PublicKey{other, pub}, Chart: chartRef, Now: now}); err != nil {
		t.Fatalf("second trusted key: %v", err)
	}

	tampered := func(env []byte) []byte {
		var e Envelope
		_ = json.Unmarshal(env, &e)
		payload, _ := base64.StdEncoding.DecodeString(e.Payload)
		payload = []byte(strings.Replace(string(payload), digestOf("b"), digestOf("evil"), 1))
		e.Payload = base64.StdEncoding.EncodeToString(payload)
		b, _ := json.Marshal(e)
		return b
	}
	expired := testFeed()
	expired.Expires = now.Add(-time.Minute)
	older := testFeed()
	older.Sequence = 4
	elsewhere := testFeed()
	elsewhere.Chart = "oci://registry.example.com/charts/other"
	badDigest := testFeed()
	badDigest.Releases[0].Digest = "sha256:abc"

	for name, c := range map[string]struct {
		env  []byte
		want string
	}{
		"untrusted key": {signed(t, testFeed(), otherPriv), "no trusted key signed the feed: it is signed by " + KeyID(other) + ", and this stack trusts " + KeyID(pub) + ": the author may have rotated keys"},
		"tampered":      {tampered(signed(t, testFeed(), priv)), "the signature of " + KeyID(pub) + ", a key this stack trusts, does not match the feed: the feed was changed after it was signed"},
		"expired":       {signed(t, expired, priv), "expired"},
		"older":         {signed(t, older, priv), "already accepted number 5"},
		"another chart": {signed(t, elsewhere, priv), "this stack installs"},
		"bad digest":    {signed(t, badDigest, priv), "digest"},
		"not json":      {[]byte("{"), "not a signed envelope"},
	} {
		if _, err := Verify(c.env, trust); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", name, err, c.want)
		}
	}
	// Each refusal is told apart, so a person is told what to do.
	for env, want := range map[string]error{
		string(signed(t, testFeed(), otherPriv)):      ErrUntrustedKey,
		string(tampered(signed(t, testFeed(), priv))): ErrBadSignature,
		string(signed(t, expired, priv)):              ErrExpired,
		string(signed(t, older, priv)):                ErrOlder,
		string(signed(t, elsewhere, priv)):            ErrOtherChart,
	} {
		if _, err := Verify([]byte(env), trust); !errors.Is(err, want) {
			t.Errorf("got %v, want %v", err, want)
		}
	}
	if _, err := Verify(signed(t, testFeed(), priv), Trust{Chart: chartRef, Now: now}); err == nil {
		t.Error("no trusted keys must refuse")
	}
}

func TestCandidates(t *testing.T) {
	f := testFeed()
	r, _ := chart.ParseRange("^1.4.0")
	take, skipped := f.Candidates(Want{Range: r, Installed: "1.4.2", Seed: "s"})
	if got := versionsOf(take); !slices.Equal(got, []string{"1.5.0"}) {
		t.Fatalf("stable in ^1.4.0: %v (skipped %v)", got, skipped)
	}
	if !slices.ContainsFunc(skipped, func(s Skip) bool {
		return s.Reason == SkipRange && strings.HasPrefix(s.Text, "2.0.0: outside the range")
	}) {
		t.Errorf("2.0.0 should be named as outside the range: %v", skipped)
	}
	if !slices.Contains(skipped, Skip{"1.4.3", SkipYanked, "1.4.3: yanked by its author"}) {
		t.Errorf("1.4.3 is newer than 1.4.2 and yanked, and should be named: %v", skipped)
	}

	take, _ = f.Candidates(Want{Range: r, Channel: "beta", Installed: "1.4.2"})
	if got := versionsOf(take); !slices.Equal(got, []string{"1.6.0", "1.5.0"}) {
		t.Fatalf("beta takes beta and stable: %v", got)
	}
	take, _ = f.Candidates(Want{Range: r, Installed: "1.4.2", Held: map[string]bool{"1.5.0": true}})
	if len(take) != 0 {
		t.Fatalf("a held version is not taken: %v", take)
	}
	take, _ = f.Candidates(Want{Range: r, Installed: "1.5.0"})
	if len(take) != 0 {
		t.Fatalf("nothing newer: %v", take)
	}
}

func TestRollout(t *testing.T) {
	f := Feed{Releases: []Release{{Version: "1.5.0", Rollout: 30}}}
	in := 0
	for i := range 1000 {
		seed := fmt.Sprint("installation-", i)
		take, _ := f.Candidates(Want{Installed: "1.4.0", Seed: seed})
		if len(take) == 1 {
			in++
			// Raising the rollout never removes one already in it.
			f.Releases[0].Rollout = 60
			if again, _ := f.Candidates(Want{Installed: "1.4.0", Seed: seed}); len(again) != 1 {
				t.Fatal("raising the rollout removed an installation")
			}
			f.Releases[0].Rollout = 30
		}
	}
	if in < 230 || in > 370 {
		t.Fatalf("30%% rollout took %d of 1000", in)
	}
}

func versionsOf(rs []Release) []string {
	var out []string
	for _, r := range rs {
		out = append(out, r.Version)
	}
	return out
}

func TestWindow(t *testing.T) {
	w, err := ParseWindow(&chart.UpdateWindow{Days: []string{"sat", "sun"}, Start: "23:00", Hours: 3, TimeZone: "Europe/Paris"})
	if err != nil {
		t.Fatal(err)
	}
	paris, _ := time.LoadLocation("Europe/Paris")
	for at, want := range map[time.Time]bool{
		time.Date(2026, 12, 5, 23, 30, 0, 0, paris): true,  // Saturday
		time.Date(2026, 12, 6, 1, 59, 0, 0, paris):  true,  // Sunday, Saturday's window
		time.Date(2026, 12, 7, 1, 0, 0, 0, paris):   true,  // Monday, Sunday's window
		time.Date(2026, 12, 7, 2, 0, 0, 0, paris):   false, // closed
		time.Date(2026, 12, 5, 22, 59, 0, 0, paris): false,
		time.Date(2026, 12, 8, 23, 30, 0, 0, paris): false, // Tuesday
	} {
		if got, _ := w.Open(at); got != want {
			t.Errorf("%s: open = %v", at, got)
		}
	}
	if s, tz := w.Cron(); s != "0 23 * * 0,6" || tz != "Europe/Paris" {
		t.Errorf("cron %q %q", s, tz)
	}
	if w.String() != "Sun and Sat, 23:00 for 3 hours, Europe/Paris" {
		t.Errorf("words: %s", w)
	}
	if next := w.Next(time.Date(2026, 12, 7, 12, 0, 0, 0, paris)); !next.Equal(time.Date(2026, 12, 12, 23, 0, 0, 0, paris)) {
		t.Errorf("next: %s", next)
	}
	d, _ := ParseWindow(nil)
	if s, tz := d.Cron(); s != "0 2 * * *" || tz != "UTC" {
		t.Errorf("default cron %q %q", s, tz)
	}
	for _, bad := range []chart.UpdateWindow{{Start: "2am"}, {Start: "24:00"}, {Hours: 25}, {Days: []string{"someday"}}, {TimeZone: "Mars/Olympus"}} {
		if _, err := ParseWindow(&bad); err == nil {
			t.Errorf("%+v should be refused", bad)
		}
	}
}

func TestFetch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/big":
			w.Write(make([]byte, MaxFeed+1))
		case "/moved":
			http.Redirect(w, r, "/feed.json", http.StatusFound)
		case "/away":
			http.Redirect(w, r, "http://updates.example.com/feed.json", http.StatusFound)
		default:
			w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer srv.Close()
	if b, err := Fetch(context.Background(), nil, srv.URL+"/feed.json"); err != nil || string(b) != `{"ok":true}` {
		t.Fatalf("loopback http: %q %v", b, err)
	}
	if b, err := Fetch(context.Background(), nil, srv.URL+"/moved"); err != nil || string(b) != `{"ok":true}` {
		t.Fatalf("a redirect that stays: %q %v", b, err)
	}
	if _, err := Fetch(context.Background(), nil, srv.URL+"/away"); err == nil || !strings.Contains(err.Error(), "not https") {
		t.Fatalf("a redirect to plain http elsewhere: %v", err)
	}
	if _, err := Fetch(context.Background(), nil, srv.URL+"/big"); err == nil {
		t.Fatal("a feed over the limit must be refused")
	}
	if _, err := Fetch(context.Background(), nil, "http://updates.example.com/feed.json"); err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("plain http elsewhere: %v", err)
	}
}

func TestListTags(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/token":
			user, pass, ok := r.BasicAuth()
			if r.URL.Query().Get("scope") != "repository:charts/notes:pull" || !ok || user != "u" || pass != "p" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Write([]byte(`{"token":"t0k"}`))
		case r.Header.Get("Authorization") != "Bearer t0k":
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="%s/token",service="reg",scope="repository:charts/notes:pull"`, srv.URL))
			w.WriteHeader(http.StatusUnauthorized)
		case r.URL.Query().Get("last") == "":
			w.Header().Set("Link", `</v2/charts/notes/tags/list?n=2&last=1.1.0>; rel="next"`)
			w.Write([]byte(`{"tags":["1.0.0","1.1.0"]}`))
		default:
			w.Write([]byte(`{"tags":["1.2.0"]}`))
		}
	}))
	defer srv.Close()
	ref := "oci://" + strings.TrimPrefix(srv.URL, "http://") + "/charts/notes"
	tags, err := ListTags(context.Background(), nil, ref, "u", "p")
	if err != nil || !slices.Equal(tags, []string{"1.0.0", "1.1.0", "1.2.0"}) {
		t.Fatalf("tags %v %v", tags, err)
	}
	_, err = ListTags(context.Background(), nil, ref, "u", "wrong")
	var refused *registry.Refused
	if err == nil || !strings.Contains(err.Error(), "refused") || !errors.As(err, &refused) || refused.Status != http.StatusUnauthorized || !refused.SignedIn {
		t.Fatalf("wrong password: %v", err)
	}
}

// A registry that knows the sign-in and will not let it read the tags
// (403, as ghcr.io answers a token without read:packages) is a refusal a
// caller can tell from any other failure.
func TestListTagsForbidden(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(`{"errors":[{"code":"DENIED","message":"denied"}]}`))
	}))
	defer srv.Close()
	ref := "oci://" + strings.TrimPrefix(srv.URL, "http://") + "/charts/notes"
	_, err := ListTags(context.Background(), nil, ref, "", "")
	var refused *registry.Refused
	if !errors.As(err, &refused) || refused.Status != http.StatusForbidden || refused.SignedIn || !strings.Contains(err.Error(), "403 Forbidden for the tags of charts/notes") {
		t.Fatalf("a 403: %v", err)
	}
}

func TestImageDigest(t *testing.T) {
	const digest = "sha256:" + "3f1c0a9e5b7d2c4e6f8a0b1c2d3e4f5a6b7c8d9e0f1a2b3c4d5e6f7a8b9c0d1e"
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/token":
			if r.URL.Query().Get("scope") != "repository:acme/updater:pull" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Write([]byte(`{"token":"anon"}`))
		case r.Header.Get("Authorization") != "Bearer anon":
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="%s/token",service="reg",scope="repository:acme/updater:pull"`, srv.URL))
			w.WriteHeader(http.StatusUnauthorized)
		case r.Method != http.MethodHead || !strings.Contains(r.Header.Get("Accept"), "application/vnd.oci.image.index.v1+json"):
			w.WriteHeader(http.StatusBadRequest)
		case r.URL.Path == "/v2/acme/updater/manifests/0.1.0":
			w.Header().Set("Docker-Content-Digest", digest)
		case r.URL.Path == "/v2/acme/updater/manifests/odd":
			w.Header().Set("Docker-Content-Digest", "md5:abc")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	if got, err := ImageDigest(context.Background(), nil, host+"/acme/updater:0.1.0"); err != nil || got != digest {
		t.Fatalf("digest %q %v", got, err)
	}
	for image, want := range map[string]string{
		host + "/acme/updater:odd":       "not sha256:HEX",
		host + "/acme/updater:gone":      "is not in its registry",
		"acme/updater:0.1.0":             "does not name its registry",
		host + "/acme/updater@" + digest: "already fixed by digest",
	} {
		if _, err := ImageDigest(context.Background(), nil, image); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", image, err, want)
		}
	}
}
