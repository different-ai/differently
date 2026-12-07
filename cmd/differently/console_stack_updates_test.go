package main

import (
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/manifest"
)

// The switch that keeps a stack up to date writes the stack's updates block,
// one key at a time, and a default value is not written: its key goes.
// Turning it on makes an exact version the range of its major version.
func TestTheUpdatesSwitchWritesTheUpdatesBlock(t *testing.T) {
	setup := strings.Replace(stackSetup, "    profile: production\n", "    profile: production\n"+
		"    updates:\n"+
		"      feed: https://updates.example.com/openwork/feed.json\n"+
		"      keys: [\"ed25519:fqdrPlNMbYXt0x0x/TJDwN7PewhrlWOZZLXjR2gVJHE=\"]\n", 1)
	c, base, file := stackConsole(t, setup, &sampleStackEngine{})
	st, _ := getStacks(t, c, base)
	up := st.Stacks[0].Updates
	if up == nil || up.Auto || up.Ranged || up.Feed != "https://updates.example.com/openwork/feed.json" || !up.Pinned ||
		up.Channel != "stable" || up.Runner != "cluster" || up.Window != "every day, 02:00 for 3 hours, UTC" || up.Next == "" {
		t.Fatalf("updates before = %+v", up)
	}

	// On: the version and the switch are written together.
	var out struct {
		Written string
		State   consoleStacksState
	}
	if code, text := postStack(t, c, base+"/local/stacks/set", setBody(st,
		change{"path": []string{"version"}, "value": "^0.18.46"},
		change{"path": []string{"updates", "auto"}, "value": true}), &out); code != 200 {
		t.Fatalf("turn on: %d %s", code, text)
	}
	st = out.State
	if got := read(t, file); !strings.Contains(got, "version: ^0.18.46") || !strings.Contains(got, "auto: true") || !strings.Contains(got, "# the auditors asked") {
		t.Errorf("after turning on:\n%s", got)
	}
	if up := st.Stacks[0].Updates; !up.Auto || !up.Ranged {
		t.Errorf("updates after turning on = %+v", up)
	}

	for _, step := range []struct {
		path  []string
		value any
		want  string // in the file after the change
		gone  string // no longer in the file: a default's key goes
	}{
		{[]string{"updates", "window", "days"}, []string{"mon", "fri"}, "- fri", ""},
		{[]string{"updates", "window", "start"}, "03:30", `start: "03:30"`, ""},
		{[]string{"updates", "window", "hours"}, 4, "hours: 4", ""},
		{[]string{"updates", "window", "timeZone"}, "Europe/Berlin", "timeZone: Europe/Berlin", ""},
		{[]string{"updates", "channel"}, "beta", "channel: beta", ""},
		{[]string{"updates", "runner"}, "external", "runner: external", ""},
		{[]string{"updates", "runner"}, "cluster", "", "runner:"},
		{[]string{"updates", "channel"}, "stable", "", "channel:"},
		{[]string{"updates", "window", "timeZone"}, "UTC", "", "timeZone:"},
		{[]string{"updates", "window", "days"}, []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}, "", "days:"},
	} {
		code, text, next := setStack(t, c, base, "openwork", st, step.path, step.value)
		if code != 200 {
			t.Fatalf("%v = %v: %d %s", step.path, step.value, code, text)
		}
		st = next
		got := read(t, file)
		if step.want != "" && !strings.Contains(got, step.want) || step.gone != "" && strings.Contains(got, step.gone) {
			t.Errorf("after %v = %v:\n%s", step.path, step.value, got)
		}
	}
	if up := st.Stacks[0].Updates; up.Window != "every day, 03:30 for 4 hours, UTC" {
		t.Errorf("window = %q", up.Window)
	}

	// What the block cannot hold is refused, and nothing is written.
	before := read(t, file)
	for _, bad := range []struct {
		path  []string
		value any
		want  string
	}{
		{[]string{"updates", "window", "days"}, []string{}, "at least one day"},
		{[]string{"updates", "window", "days"}, []string{"someday"}, "a day is one of"},
		{[]string{"updates", "window", "start"}, "25:00", "HH:MM"},
		{[]string{"updates", "window", "hours"}, 0, "1 to 24 hours"},
		{[]string{"updates", "window", "hours"}, 2.5, "1 to 24 hours"},
		{[]string{"updates", "window", "timeZone"}, "Mars/Olympus", "not a time zone"},
		{[]string{"updates", "channel"}, "Beta!", "channel is a name"},
		{[]string{"updates", "runner"}, "elsewhere", "in the cluster or on a machine"},
		{[]string{"updates", "auto"}, "yes", "true or false"},
		{[]string{"updates", "feed"}, "https://elsewhere.example.com/feed.json", "edited in the setup file"},
		{[]string{"updates", "keys"}, []string{"ed25519:AAAA"}, "edited in the setup file"},
		{[]string{"version"}, "^not.a.version", "range"},
	} {
		if code, text, _ := setStack(t, c, base, "openwork", st, bad.path, bad.value); code != 400 || !strings.Contains(text, bad.want) || read(t, file) != before {
			t.Errorf("%v = %v: status %d %s", bad.path, bad.value, code, text)
		}
	}

	// Off: the switch's key goes and the range stays, so diff still says
	// when a newer version is out.
	code, text, st := setStack(t, c, base, "openwork", st, []string{"updates", "auto"}, false)
	if got := read(t, file); code != 200 || st.Stacks[0].Updates.Auto || strings.Contains(got, "auto:") || !strings.Contains(got, "version: ^0.18.46") {
		t.Errorf("turn off: %d %s\n%s", code, text, got)
	}
	if _, err := manifest.Load(file); err != nil {
		t.Errorf("the file the page wrote does not load: %v\n%s", err, read(t, file))
	}

	// A range written by hand that crosses a major version says so; the
	// switch's own ^ never does.
	for _, c := range []struct{ version, at, want string }{
		{"^0.18.46", "0.18.80", ""},
		{"*", "0.18.80", "0.19.0"},
		{">=1.4.0", "1.5.0", "2.0.0"},
		{"0.18.46", "0.18.46", ""},
	} {
		entry := consoleStackEntry{Name: "openwork"}
		entry.Stack.Version, entry.Stack.Release = c.version, "oci://ghcr.io/different-ai/charts/openwork-ee"
		if got := consoleUpdatesOf(entry, "", c.at).Breaking; got != c.want {
			t.Errorf("%s at %s: breaking %q, want %q", c.version, c.at, got, c.want)
		}
	}

	// A chart from a folder has no switch: updates follow an oci:// release.
	c, base, _ = stackConsole(t, strings.Replace(stackSetup, "oci://ghcr.io/different-ai/charts/openwork-ee", "./charts/openwork", 1), &sampleStackEngine{})
	if st, _ := getStacks(t, c, base); st.Stacks[0].Updates != nil {
		t.Errorf("a folder chart has updates: %+v", st.Stacks[0].Updates)
	}
}
