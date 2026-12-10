package main

import (
	"errors"
	"strings"
	"testing"
)

// A version the updater in the cluster cannot read because a cloud call
// failed waits as a hold that status and the console show, and points at
// the updater's own identity, which a person's run does not use.
func TestARefusalFromTheCloudPointsAtTheUpdatersIdentity(t *testing.T) {
	err := errors.New("needs: gcloud: ERROR: (gcloud.storage.hmac.list) [updater@acme.iam.gserviceaccount.com] does not have permission")
	h := refusedHold(holdWords{stack: "notes", auto: true, inCluster: true}, "1.1.2", err)
	if h.Reason != holdRefused || !strings.HasPrefix(h.Why, "1.1.2 cannot be installed: needs: gcloud: ") || len(h.Do) != 2 ||
		h.Do[1] != "If that reads it from your machine, the updater's identity on the cloud lacks a right it was given, or its binding was removed: differently apply --stack notes gives it again" {
		t.Fatalf("hold: %+v", h)
	}
	if !strings.Contains(h.line(), "differently apply --stack notes gives it again") {
		t.Errorf("the record's line lacks the step: %s", h.line())
	}
	// Without the updater in the cluster, nothing names its identity.
	if h := refusedHold(holdWords{stack: "notes"}, "1.1.2", err); len(h.Do) != 1 {
		t.Errorf("no updater in the cluster: %+v", h.Do)
	}
}
