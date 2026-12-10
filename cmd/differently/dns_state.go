package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/different-ai/differently/internal/dnsrecord"
	"github.com/different-ai/differently/internal/manifest"
)

// A DNS entry's state is whether its provider still holds every record the
// entry wants: read as cloud dns diff reads it, with dnsrecord's Plan, and
// said by differently status and the local console. Reading it writes
// nothing at the provider or on the stack's platform.

// dnsEntry is the setup file's DNS entry of that name. In a workflow that
// signed the cloud's CLI in itself (DIFFERENTLY_CLOUD_SIGN_IN), a Route 53
// entry's profile is left out, as a target's is: it is a person's sign-in.
func dnsEntry(m *manifest.Manifest, name string) (dnsrecord.Spec, error) {
	s, ok := m.DNS[name]
	if !ok {
		return s, fmt.Errorf("setup file has no dns entry %q", name)
	}
	environment, err := cloudSignInFromEnvironment()
	if err != nil {
		return s, err
	}
	if environment {
		s.Profile = ""
	}
	return s, nil
}

// dnsWants is what an entry wants written: the records its stack's
// platform says, or the entry's one address.
func dnsWants(ctx context.Context, m *manifest.Manifest, file string, s dnsrecord.Spec) (stackRecords, error) {
	if s.Stack != "" {
		return stackDNSRecords(ctx, m, file, s.Stack)
	}
	address := s.Address
	if s.IngressContext != "" {
		var state ingressState
		if err := state.readService(ctx, s.IngressContext); err != nil {
			return stackRecords{}, err
		}
		if !state.loadBalancer || state.Address == "" {
			return stackRecords{}, errors.New("ingress has no load balancer address; supply address for an independently reachable ingress")
		}
		if state.multipleAddresses {
			return stackRecords{}, errors.New("ingress has multiple addresses; set address to the one this DNS record should use")
		}
		address = state.Address
	}
	w, err := s.AddressWant(address)
	if err != nil {
		return stackRecords{}, err
	}
	return stackRecords{Wants: []dnsrecord.Want{w}}, nil
}

// The states of a DNS entry.
const (
	// dnsMatches: the provider holds every record the entry wants.
	dnsMatches = "matches"
	// dnsDiffers: a record is missing, has another value, or the
	// provider holds a record there that the entry does not write.
	dnsDiffers = "differs"
	// dnsWaiting: no record of the entry in its zone is known yet, such
	// as a load balancer that is not made yet.
	dnsWaiting = "waiting"
	// dnsUnknown: the provider or the stack's platform could not be
	// read, or the entry could not be compared with the provider.
	dnsUnknown = "unknown"
)

// dnsEntryState is one DNS entry's state, with its records as the provider
// holds them and as the entry wants them.
type dnsEntryState struct {
	Entry    string `json:"entry"`
	Stack    string `json:"stack,omitempty"`
	Provider string `json:"provider"`
	Zone     string `json:"zone"`
	// State is matches, differs, waiting or unknown.
	State string `json:"state"`
	// Text says the state in a sentence, with the reason.
	Text    string             `json:"text"`
	Records []dnsrecord.Change `json:"records,omitempty"`
	// Notes are what the entry does not write, and why.
	Notes []string `json:"notes,omitempty"`
	// Review is the value cloud dns apply takes for these records.
	Review string `json:"review,omitempty"`
}

// readDNSState reads an entry's records as cloud dns diff does: its
// provider first, then what it wants, from wants. A provider or platform
// that cannot be read is unknown, never a failure of the stack.
func readDNSState(ctx context.Context, name string, s dnsrecord.Spec, wants func(context.Context) (stackRecords, error)) dnsEntryState {
	st := dnsEntryState{Entry: name, Stack: s.Stack, Provider: s.Provider, Zone: s.Zone, State: dnsUnknown}
	client, err := dnsrecord.Connect(ctx, s, toolRun)
	if err != nil {
		st.Text = "the provider could not be read: " + firstLine(err.Error())
		return st
	}
	r, err := wants(ctx)
	if err != nil {
		what := "the stack's records could not be read: "
		if s.Stack == "" {
			what = "the entry's address could not be read: "
		}
		st.Text = what + firstLine(err.Error())
		return st
	}
	p, err := client.Plan(ctx, s, r.Wants, r.Waits)
	st.Records, st.Notes, st.Review = p.Changes, p.Notes, p.Review
	differ := 0
	for _, c := range p.Changes {
		if c.Action != "matches" {
			differ++
		}
	}
	var held *dnsrecord.DiffersError
	switch {
	case err != nil && errors.As(err, &held):
		// Whole, on one line: its last line is the replace list to give.
		st.State, st.Text = dnsDiffers, "records differ: "+strings.Join(strings.Fields(err.Error()), " ")
	case err != nil && differ > 0:
		verb := fmt.Sprintf("%d records differ", differ)
		if differ == 1 {
			verb = "1 record differs"
		}
		st.State, st.Text = dnsDiffers, verb+", and the rest could not be compared: "+firstLine(err.Error())
	case err != nil:
		st.Text = "could not be compared: " + firstLine(err.Error())
	case len(p.Changes) == 0:
		st.State, st.Text = dnsWaiting, "no record of the entry is known yet; each note says why"
	case differ == 0:
		st.State, st.Text = dnsMatches, "every record matches"
	default:
		st.State = dnsDiffers
		st.Text = fmt.Sprintf("%d of %d records differ; differently cloud dns diff %s shows them with a review value", differ, len(p.Changes), name)
	}
	return st
}

// dnsCommands are the commands that show and write an entry's records: the
// diff, and the apply with the review value when there is one.
func dnsCommands(name, file, review string) []string {
	out := []string{shellLine([]string{"differently", "cloud", "dns", "diff", name, "-f", file})}
	if review != "" {
		out = append(out, shellLine([]string{"differently", "cloud", "dns", "apply", name, "--review", review, "-f", file}))
	}
	return out
}
