package chart

import (
	"slices"
	"testing"
)

func TestRanges(t *testing.T) {
	cases := []struct {
		r       string
		in, out []string
	}{
		{"1.2.3", []string{"1.2.3", "v1.2.3"}, []string{"1.2.4", "1.2.3-rc.1"}},
		{"^1.2.3", []string{"1.2.3", "1.9.0"}, []string{"1.2.2", "2.0.0", "2.0.0-rc.1", "1.3.0-rc.1"}},
		{"^0.18.0", []string{"0.18.0", "0.18.80"}, []string{"0.19.0", "0.17.9"}},
		{"^0.0.3", []string{"0.0.3"}, []string{"0.0.4"}},
		{"~1.2.3", []string{"1.2.3", "1.2.9"}, []string{"1.3.0"}},
		{"~1", []string{"1.0.0", "1.9.9"}, []string{"2.0.0"}},
		{"1.2.x", []string{"1.2.0", "1.2.9"}, []string{"1.3.0"}},
		{"1.x", []string{"1.0.0", "1.99.0"}, []string{"2.0.0", "0.9.0"}},
		{"1", []string{"1.4.0"}, []string{"2.0.0"}},
		{"*", []string{"0.0.1", "9.9.9"}, []string{"1.0.0-rc.1"}},
		{">=1.2.0 <2", []string{"1.2.0", "1.99.1"}, []string{"2.0.0", "1.1.9"}},
		{">= 1.2.0", []string{"1.2.0"}, []string{"1.1.0"}},
		{">1.2", []string{"1.3.0"}, []string{"1.2.9"}},
		{"<=1.2", []string{"1.2.9"}, []string{"1.3.0"}},
		{"1.2.3 - 1.4", []string{"1.2.3", "1.4.9"}, []string{"1.5.0", "1.2.2"}},
		{"^1.2.0 || ^2.1.0", []string{"1.3.0", "2.1.5"}, []string{"2.0.0", "3.0.0"}},
		{"^1.5.0-rc.1", []string{"1.5.0-rc.1", "1.5.0-rc.2", "1.5.0", "1.6.0"}, []string{"1.6.0-rc.1", "1.4.0"}},
	}
	for _, c := range cases {
		r, err := ParseRange(c.r)
		if err != nil {
			t.Fatalf("%s: %v", c.r, err)
		}
		for _, v := range c.in {
			if !r.Contains(v) {
				t.Errorf("%s should contain %s", c.r, v)
			}
		}
		for _, v := range c.out {
			if r.Contains(v) {
				t.Errorf("%s should not contain %s", c.r, v)
			}
		}
	}
}

func TestRangeRefusals(t *testing.T) {
	for _, s := range []string{"", "^a.b", "1.2.3.4", "01.2.3", ">x", "1.2-rc.1"} {
		if _, err := ParseRange(s); err == nil {
			t.Errorf("%q should be refused", s)
		}
	}
}

func TestIsRange(t *testing.T) {
	for s, want := range map[string]bool{"1.2.3": false, "v1.2.3": false, "1.2.3-rc.1": false, "": false,
		"^1.2.3": true, "1.2": true, "1": true, "*": true, "1.x": true, ">=1 <2": true, "1 || 2": true} {
		if got := IsRange(s); got != want {
			t.Errorf("IsRange(%q) = %v", s, got)
		}
	}
}

func TestNewestInRange(t *testing.T) {
	r, _ := ParseRange("^1.2.0")
	got := r.Filter([]string{"1.2.0", "2.0.0", "1.10.1", "1.9.0", "v1.3.0", "1.11.0-rc.1", "latest"})
	if want := []string{"1.10.1", "1.9.0", "1.3.0", "1.2.0"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if r.Newest([]string{"3.0.0"}) != "" {
		t.Fatal("nothing is in range")
	}
}

// Breaking says when a range takes a version npm's ^ would not, which an
// automatic update then takes without a person.
func TestRangeBreaking(t *testing.T) {
	for _, c := range []struct{ r, from, want string }{
		{"^1.4.0", "1.4.2", ""},
		{"~1.4.0", "1.4.2", ""},
		{"1.x", "1.4.2", ""},
		{"^0.18.0", "0.18.75", ""},
		{"*", "1.4.2", "2.0.0"},
		{"x", "0.18.75", "0.19.0"},
		{">=1.4.0", "1.4.2", "2.0.0"},
		{"^1.4.0 || ^3.0.0", "1.4.2", "2.0.0"},
		{">=0.18.0 <1", "0.18.75", "0.19.0"},
		{"^0.0.3", "0.0.3", ""},
		{"0.0.x", "0.0.3", "0.0.4"},
	} {
		r, err := ParseRange(c.r)
		if err != nil {
			t.Fatal(err)
		}
		if got := r.Breaking(c.from); got != c.want {
			t.Errorf("%s from %s: Breaking = %q, want %q", c.r, c.from, got, c.want)
		}
	}
}
