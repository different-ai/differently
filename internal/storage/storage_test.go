package storage

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/different-ai/differently/internal/storage/storagetest"
	"github.com/different-ai/differently/internal/workspace"
	"github.com/different-ai/differently/pkg/api"
)

type storageFixture struct {
	service *Service
	catalog *storagetest.Objects
	azure   *storagetest.Objects
	gcs     *storagetest.Objects
	pools   []Pool
	clock   time.Time
	now     atomic.Int64
}

func fixture() *storageFixture {
	f := &storageFixture{catalog: storagetest.NewObjects(), azure: storagetest.NewObjects(), gcs: storagetest.NewObjects(), clock: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
	f.now.Store(f.clock.Unix())
	f.pools = []Pool{
		{StoragePool: api.StoragePool{Name: "azure", Provider: "azure", Region: "eastus", Residency: []string{"us"}, Enabled: true}, Objects: f.azure, Fingerprint: "azure-one"},
		{StoragePool: api.StoragePool{Name: "gcs", Provider: "gcs", Region: "us-east1", Residency: []string{"us"}, Enabled: true}, Objects: f.gcs, Fingerprint: "gcs-one"},
	}
	f.restart()
	return f
}
func (f *storageFixture) restart() {
	f.service = New(f.catalog, f.pools, 1024)
	f.service.Now = func() time.Time { return time.Unix(f.now.Load(), 0).UTC() }
}
func (f *storageFixture) advance(d time.Duration) { f.now.Add(int64(d / time.Second)) }
func allocate(t *testing.T, s *Service, tenant Tenant, key, pool, retention string, max int64) api.StorageAllocation {
	t.Helper()
	req := api.StorageCreateRequest{StoragePlacementRequest: api.StoragePlacementRequest{StoragePlacement: api.StoragePlacement{
		StorageRequirements: api.StorageRequirements{Pool: pool, Residency: []string{"us"}},
	}}, Retention: retention, MaxBytes: max}
	preview := Place(s.Pools(), req.StoragePlacement, nil, nil)
	a, _, err := s.Create(t.Context(), tenant, req, preview, key)
	if err != nil {
		t.Fatal(err)
	}
	return a
}
func manifestFor(name, data string) api.WorkspaceManifest {
	return api.WorkspaceManifest{Version: 1, Files: []api.WorkspaceFile{{Path: name, Size: int64(len(data)), Mode: 0644, SHA256: workspace.SHA([]byte(data))}}}
}
func writeVersion(t *testing.T, s *Service, tenant Tenant, id, key, base, name, content string) api.StorageVersion {
	t.Helper()
	v, err := s.BeginVersion(t.Context(), tenant, id, api.StorageVersionRequest{BaseVersion: base, Manifest: manifestFor(name, content)}, key, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Upload(t.Context(), tenant, id, v.ID, 0, strings.NewReader(content), ""); err != nil {
		t.Fatal(err)
	}
	v, err = s.Commit(t.Context(), tenant, id, v.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestStorageQuotaCASAndCleanup(t *testing.T) {
	f := fixture()
	s := f.service
	tenant := Tenant{Org: "org", Project: "quota", Limit: 8}
	a := allocate(t, s, tenant, "first", "azure", api.StoragePurge, 16)
	b := allocate(t, s, tenant, "second", "gcs", api.StorageRetain, 16)
	type attempt struct {
		aid     string
		version api.StorageVersion
		err     error
	}
	results := make(chan attempt, 8)
	for i := range 8 {
		go func() {
			aid := a.ID
			if i%2 == 1 {
				aid = b.ID
			}
			v, err := s.BeginVersion(t.Context(), tenant, aid, api.StorageVersionRequest{Manifest: manifestFor("file", "12345678")}, fmt.Sprint(i), "")
			results <- attempt{aid, v, err}
		}()
	}
	var winner attempt
	var won, denied int
	for range 8 {
		r := <-results
		switch {
		case r.err == nil:
			winner = r
			won++
		case api.IsCode(r.err, api.CodeQuotaExceeded):
			denied++
		default:
			t.Fatal(r.err)
		}
	}
	if won != 1 || denied != 7 {
		t.Fatalf("successful reservations=%d, rejected=%d", won, denied)
	}
	if err := s.Upload(t.Context(), tenant, winner.aid, winner.version.ID, 0, strings.NewReader("1234567891234"), ""); !api.IsCode(err, api.CodeInvalidRequest) {
		t.Fatal("oversized upload accepted")
	}
	if err := s.Upload(t.Context(), tenant, winner.aid, winner.version.ID, 0, strings.NewReader("87654321"), ""); !api.IsCode(err, api.CodeInvalidRequest) {
		t.Fatal("same-size tamper accepted")
	}
	if _, err := s.Commit(t.Context(), tenant, winner.aid, winner.version.ID, ""); !api.IsCode(err, api.CodeConflict) {
		t.Fatal("incomplete version committed")
	}
	other := Tenant{Org: "org", Project: "unrelated"}
	if _, err := s.Get(t.Context(), other, winner.aid); !api.IsCode(err, api.CodeNotFound) {
		t.Fatal("allocation disclosed to another project")
	}
	f.advance(ReservationLifetime + time.Second)
	s.Sweep(t.Context(), nil)
	u, err := s.Usage(t.Context(), tenant)
	if err != nil || u.Usage.ReservedBytes != 0 {
		t.Fatalf("expired reservation retained: %+v %v", u, err)
	}
	if err := s.Upload(t.Context(), tenant, winner.aid, winner.version.ID, 0, strings.NewReader("12345678"), ""); !api.IsCode(err, api.CodeConflict) {
		t.Fatal("expired upload accepted")
	}
	writeVersion(t, s, tenant, a.ID, "new", "", "README", "contents")
	if _, err = s.Release(t.Context(), tenant, a.ID); err != nil {
		t.Fatal(err)
	}
	s.Sweep(t.Context(), nil)
	got, err := s.Get(t.Context(), tenant, a.ID)
	if err != nil || got.Status != "purged" || got.Usage.RetainedBytes != 0 {
		t.Fatalf("purge incomplete: %+v %v", got, err)
	}
	if _, err = s.Version(t.Context(), tenant, a.ID, "current"); !api.IsCode(err, api.CodeNotFound) {
		t.Fatalf("purged version readable: %v", err)
	}
}

func TestStorageMigrationAndReplicaRecovery(t *testing.T) {
	f := fixture()
	s := f.service
	tenant := Tenant{Org: "org", Project: "migration", Limit: 256}
	a := allocate(t, s, tenant, "a", "azure", api.StorageRetain, 256)
	v1 := writeVersion(t, s, tenant, a.ID, "first", "", "deleted.txt", "first")
	op, err := s.StartCopy(t.Context(), tenant, a.ID, "migrate", "gcs", api.StoragePurge, false, "move")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.StepCopy(t.Context(), tenant, a.ID, op.ID); err != nil {
		t.Fatal(err)
	}
	v2 := writeVersion(t, s, tenant, a.ID, "second", v1.ID, "final.txt", "replacement")
	f.gcs.FailWrites.Store(true)
	if err := s.StepCopy(t.Context(), tenant, a.ID, op.ID); !api.IsCode(err, api.CodeProviderUnavailable) {
		t.Fatalf("expected interrupted copy: %v", err)
	}
	old, err := s.Get(t.Context(), tenant, a.ID)
	if err != nil || old.Home.Name != "azure" || old.CurrentVersion != v2.ID {
		t.Fatalf("authority changed before cutover: %+v %v", old, err)
	}
	f.gcs.FailWrites.Store(false)
	f.advance(3 * time.Minute)
	f.restart()
	s = f.service
	if err := s.StepCopy(t.Context(), tenant, a.ID, op.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.StepCopy(t.Context(), tenant, a.ID, op.ID); err != nil {
		t.Fatal(err)
	}
	fenced, err := s.Operation(t.Context(), tenant, a.ID, op.ID)
	if err != nil || fenced.Status != "cutover" {
		t.Fatalf("write fence did not persist: %+v %v", fenced, err)
	}
	if _, err := s.BeginVersion(t.Context(), tenant, a.ID, api.StorageVersionRequest{BaseVersion: v2.ID, Manifest: manifestFor("new", "late")}, "late", ""); !api.IsCode(err, api.CodeConflict) {
		t.Fatalf("late writer accepted: %v", err)
	}
	f.restart()
	s = f.service
	if err := s.StepCopy(t.Context(), tenant, a.ID, op.ID); err != nil {
		t.Fatal(err)
	}
	s.Sweep(t.Context(), nil)
	assertFile := func(version, copy, want, pool string) {
		t.Helper()
		data, _, home, err := s.DownloadFrom(t.Context(), tenant, a.ID, version, 0, copy)
		if err != nil || string(data) != want || home != pool {
			t.Fatalf("read from pool %s: %q %v", home, data, err)
		}
	}
	assertFile(v1.ID, "", "first", "gcs")
	assertFile("current", "", "replacement", "gcs")
	m, err := s.Version(t.Context(), tenant, a.ID, "current")
	if err != nil || len(m.Manifest.Files) != 1 || m.Manifest.Files[0].Path != "final.txt" {
		t.Fatalf("deleted file reappeared: %+v %v", m, err)
	}

	rep, err := s.StartCopy(t.Context(), tenant, a.ID, "replica", "azure", "", false, "replica")
	if err != nil {
		t.Fatal(err)
	}
	s.Sweep(t.Context(), nil)
	s.Sweep(t.Context(), nil)
	assertFile("current", rep.ID, "replacement", "azure")
	v3 := writeVersion(t, s, tenant, a.ID, "third", v2.ID, "final.txt", "last")
	if _, _, _, err := s.DownloadFrom(t.Context(), tenant, a.ID, "current", 0, rep.ID); !api.IsCode(err, api.CodeConflict) {
		t.Fatal("stale replica acknowledged current read")
	}
	assertFile(v2.ID, rep.ID, "replacement", "azure")
	refreshed, err := s.StartCopy(t.Context(), tenant, a.ID, "replica", "azure", "", true, "refresh")
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		s.Sweep(t.Context(), nil)
	}
	assertFile(v3.ID, refreshed.ID, "last", "azure")
	if err = s.DeleteCopy(t.Context(), tenant, a.ID, refreshed.ID); err != nil {
		t.Fatal(err)
	}
	s.Sweep(t.Context(), nil)
	s.CheckDestination = func(_ context.Context, _ Tenant, _ api.StorageAllocation, p api.StoragePool) error {
		if p.Name == "azure" {
			return api.Errorf(api.CodeNoEligiblePool, "residency")
		}
		return nil
	}
	if _, err = s.StartCopy(t.Context(), tenant, a.ID, "replica", "azure", "", false, "denied"); !api.IsCode(err, api.CodeNoEligiblePool) {
		t.Fatal("forbidden replica accepted")
	}
	s.CheckDestination = nil
	back, err := s.StartCopy(t.Context(), tenant, a.ID, "migrate", "azure", api.StoragePurge, false, "back")
	if err != nil {
		t.Fatal(err)
	}
	for range 7 {
		s.Sweep(t.Context(), nil)
	}
	back, err = s.Operation(t.Context(), tenant, a.ID, back.ID)
	if err != nil || back.Status != "succeeded" {
		t.Fatalf("return migration did not succeed: %+v %v", back, err)
	}
	assertFile(v3.ID, "", "last", "azure")
	meta, err := s.Get(t.Context(), tenant, a.ID)
	if err != nil || meta.ID != a.ID || meta.Usage.ReplicaBytes != 0 || meta.Usage.OldCopyBytes != 0 {
		t.Fatalf("wrong allocation or leftover copies: %+v %v", meta, err)
	}
}

func TestStoragePlacementReasons(t *testing.T) {
	f := fixture()
	policy := []api.PlacementPolicy{{Scope: "org:o", StoragePreferredRegion: "us-east1"}}
	r := api.StoragePlacement{}
	out := Place(f.service.Pools(), r, policy, nil)
	if out.Selected.Pool.Name != "gcs" {
		t.Fatal("organization preference ignored")
	}
	r.UserRegion = "eastus"
	out = Place(f.service.Pools(), r, policy, nil)
	if out.Selected.Pool.Name != "azure" {
		t.Fatal("user preference ignored")
	}
	r.ComputePool, r.CoLocation = "exec", "require"
	out = Place(f.service.Pools(), r, policy, []ComputeCandidate{{Pool: "exec", Region: "us-east1"}})
	if out.Selected.Pool.Name != "gcs" || out.Candidates[0].Eligible {
		t.Fatal("hard co-location did not reject Azure")
	}
	r.Regions = []string{"US-EAST1"}
	out = Place(f.service.Pools(), r, policy, []ComputeCandidate{{Pool: "exec", Region: "us-east1"}})
	if out.Selected == nil || out.Selected.Pool.Name != "gcs" {
		t.Fatal("provider region capitalization altered eligibility")
	}
	r.Residency = []string{"eu"}
	out = Place(f.service.Pools(), r, policy, []ComputeCandidate{{Pool: "exec", Region: "us-east1"}})
	if out.Selected != nil {
		t.Fatal("residency widened")
	}
}
