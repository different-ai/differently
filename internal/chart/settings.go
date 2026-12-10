package chart

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// A new chart version may change what a stack's entry in the setup file
// gives: an input or a Secret key the installed version asked for may be
// gone, and another may take its place. Plan then refuses the entry as
// written, one problem per line. CompareSettings says the same thing as a
// change a person makes: what the new version dropped, what it now asks
// for, and the edit to the stack's entry that makes it fit.

// The kinds of a setting.
const (
	SettingInput = "input"
	SettingKey   = "key"
	SettingPart  = "part"
	SettingNeed  = "need"
)

// Setting is one input, Secret key, part or need of a stack's entry.
type Setting struct {
	// Kind is input, key, part or need.
	Kind string `json:"kind"`
	Name string `json:"name"`
	// Path is where the setting is written in the stack's entry, as Plan's
	// problems name it: inputs.mailHost, secrets.EMAIL_URL, parts, needs.cache.
	Path string `json:"path"`
	// Description is the chart's own words for it, from the version that
	// asks for it.
	Description string `json:"description,omitempty"`
	// Example is the chart's example value of an input, which the edit
	// offers; never a key's value.
	Example  string `json:"example,omitempty"`
	Optional bool   `json:"optional,omitempty"`
}

// SettingsChange is how a chart version's description changes the
// settings a stack's entry gives, against the version installed.
type SettingsChange struct {
	// From is the installed version, "" when its description could not be
	// read: then Dropped and Added are empty, and Remove and Give still say
	// what the new version refuses.
	From string `json:"from,omitempty"`
	To   string `json:"to"`
	// Dropped is what From asked of this stack and To no longer does;
	// Added is what To asks of it that From did not.
	Dropped []Setting `json:"dropped,omitempty"`
	Added   []Setting `json:"added,omitempty"`
	// Remove is what the entry gives that To refuses, and Give what To
	// cannot do without that the entry does not give: the edit.
	Remove []Setting `json:"remove,omitempty"`
	Give   []Setting `json:"give,omitempty"`
}

// CompareSettings compares the settings the stack s gives with what the
// description to asks for, and to with from, the installed version's
// description. from may be nil.
func CompareSettings(from, to *Description, fromVersion, toVersion string, s Stack) SettingsChange {
	c := SettingsChange{To: toVersion}
	now := settingsOf(to, s.Parts)
	if from != nil {
		c.From = fromVersion
		was := settingsOf(from, s.Parts)
		for _, k := range sortedKeys(was) {
			if _, ok := now[k]; !ok {
				c.Dropped = append(c.Dropped, was[k])
			}
		}
		for _, k := range sortedKeys(now) {
			if _, ok := was[k]; !ok {
				c.Added = append(c.Added, now[k])
			}
		}
	}

	// The edit: what Plan refuses in the entry, and what it asks for that
	// the entry leaves out.
	eff := to.with(to.partsOn(s.Parts))
	keys := allKeys(eff)
	for _, p := range s.Parts {
		if _, ok := to.Parts[p]; !ok {
			c.Remove = append(c.Remove, Setting{Kind: SettingPart, Name: p, Path: "parts"})
		}
	}
	for _, in := range sortedKeys(s.Inputs) {
		if _, ok := eff.Inputs[in]; !ok {
			c.Remove = append(c.Remove, Setting{Kind: SettingInput, Name: in, Path: "inputs." + in})
		}
	}
	for _, k := range sortedKeys(s.Secrets) {
		if src, ok := keys[k]; !ok || src.kind() != "" {
			c.Remove = append(c.Remove, Setting{Kind: SettingKey, Name: k, Path: "secrets." + k})
		}
	}
	for _, n := range sortedKeys(s.Needs) {
		if _, ok := eff.Needs[n]; !ok {
			c.Remove = append(c.Remove, Setting{Kind: SettingNeed, Name: n, Path: "needs." + n})
		}
	}
	for _, k := range sortedKeys(now) {
		st := now[k]
		switch {
		case st.Optional:
		case st.Kind == SettingInput && s.Inputs[st.Name] == "":
			c.Give = append(c.Give, st)
		case st.Kind == SettingKey && s.Secrets[st.Name] == "":
			c.Give = append(c.Give, st)
		}
	}
	return c
}

// Empty says the entry needs no change for To.
func (c SettingsChange) Empty() bool { return len(c.Remove) == 0 && len(c.Give) == 0 }

// Explains says whether one of Plan's problems is a line of this change:
// it names a setting the change removes or gives.
func (c SettingsChange) Explains(problem string) bool {
	for _, st := range append(append([]Setting(nil), c.Remove...), c.Give...) {
		if st.Kind == SettingPart {
			if strings.HasPrefix(problem, "parts: the chart has no part "+st.Name+";") {
				return true
			}
			continue
		}
		if strings.HasPrefix(problem, st.Path+":") {
			return true
		}
	}
	return false
}

// Words says the change in a sentence or two: Summary, then Instruction.
func (c SettingsChange) Words(stack string) string {
	sum, ins := c.Summary(), c.Instruction(stack)
	if sum != "" && ins != "" {
		return sum + ". " + ins
	}
	return sum + ins
}

// Summary says what To dropped and what it asks for now, "" when the
// installed description was not read or nothing changed.
func (c SettingsChange) Summary() string {
	var out []string
	if len(c.Dropped) > 0 {
		out = append(out, fmt.Sprintf("%s no longer asks for %s", c.To, settingList(c.Dropped)))
	}
	if len(c.Added) > 0 {
		out = append(out, fmt.Sprintf("%s now asks for %s", c.To, settingList(c.Added)))
	}
	return strings.Join(out, "; ")
}

// Instruction says what to remove from and add to the stack's entry, ""
// when nothing.
func (c SettingsChange) Instruction(stack string) string {
	var edit []string
	if len(c.Remove) > 0 {
		edit = append(edit, "remove "+pathList(c.Remove))
	}
	if len(c.Give) > 0 {
		give := "add " + pathList(c.Give)
		if slices.ContainsFunc(c.Give, func(s Setting) bool { return s.Kind == SettingKey }) {
			give += " (a key as a credential reference: secret:NAME, env:NAME or file:/path, never the value)"
		}
		edit = append(edit, give)
	}
	if len(edit) == 0 {
		return ""
	}
	return fmt.Sprintf("In the setup file's entry for stack %s, %s", stack, strings.Join(edit, ", and "))
}

// Edit is the change to the stack's entry, as lines of the setup file:
// "-" before a line to remove and "+" before one to add. A value is never
// shown, since an input may be a person's address: only the line's name.
func (c SettingsChange) Edit(stack string) []string {
	if c.Empty() {
		return nil
	}
	lines := []string{"  stacks:", "    " + stack + ":"}
	section := func(kind, title string) {
		var rows []string
		for _, st := range c.Remove {
			if st.Kind != kind {
				continue
			}
			if kind == SettingPart {
				rows = append(rows, "-       - "+st.Name)
				continue
			}
			rows = append(rows, "-       "+st.Name+": …")
		}
		for _, st := range c.Give {
			if st.Kind != kind {
				continue
			}
			value := "…"
			switch {
			case kind == SettingKey:
				value = "env:" + st.Name
			case st.Example != "":
				value = strconv.Quote(st.Example)
			}
			row := "+       " + st.Name + ": " + value
			if st.Description != "" {
				row += "   # " + firstSentence(st.Description)
			}
			rows = append(rows, row)
		}
		if len(rows) > 0 {
			lines = append(append(lines, "      "+title+":"), rows...)
		}
	}
	section(SettingPart, "parts")
	section(SettingInput, "inputs")
	section(SettingKey, "secrets")
	section(SettingNeed, "needs")
	return lines
}

// partsOn is the parts of d a stack that names asked turns on: each one d
// has, and each part those require. A part d does not have is left out.
func (d *Description) partsOn(asked []string) []string {
	var on []string
	seen := map[string]bool{}
	var turnOn func(string)
	turnOn = func(p string) {
		def, ok := d.Parts[p]
		if seen[p] || !ok {
			return
		}
		seen[p] = true
		for _, r := range def.Requires {
			turnOn(r)
		}
		on = append(on, p)
	}
	for _, p := range asked {
		turnOn(p)
	}
	return on
}

// settingsOf is what a description asks of a stack that names parts: each
// input, each Secret key the person supplies, each need and each part the
// stack names, by kind and name.
func settingsOf(d *Description, parts []string) map[string]Setting {
	on := d.partsOn(parts)
	eff := d.with(on)
	out := map[string]Setting{}
	for name, in := range eff.Inputs {
		out[SettingInput+" "+name] = Setting{Kind: SettingInput, Name: name, Path: "inputs." + name, Description: in.Description, Example: in.Example, Optional: in.Optional}
	}
	for key, src := range allKeys(eff) {
		if src.kind() == "" {
			out[SettingKey+" "+key] = Setting{Kind: SettingKey, Name: key, Path: "secrets." + key, Description: src.Description, Optional: src.Optional}
		}
	}
	for name, n := range eff.Needs {
		out[SettingNeed+" "+name] = Setting{Kind: SettingNeed, Name: name, Path: "needs." + name, Description: n.Type, Optional: n.Optional}
	}
	for _, p := range on {
		if slices.Contains(parts, p) {
			out[SettingPart+" "+p] = Setting{Kind: SettingPart, Name: p, Path: "parts", Description: d.Parts[p].Description}
		}
	}
	return out
}

// allKeys is every Secret key a description's Secrets read, by name.
func allKeys(eff *Description) map[string]Source {
	every := copyMap(eff.Secret.Keys)
	for _, sec := range eff.Secrets {
		for k, src := range sec.Keys {
			every[k] = src
		}
	}
	return every
}

// settingList names settings by kind: "inputs mailHost and mailPort, Secret
// key SMTP_PASS".
func settingList(list []Setting) string {
	titles := map[string][2]string{
		SettingInput: {"input", "inputs"}, SettingKey: {"Secret key", "Secret keys"},
		SettingPart: {"part", "parts"}, SettingNeed: {"need", "needs"},
	}
	var out []string
	for _, kind := range []string{SettingInput, SettingKey, SettingPart, SettingNeed} {
		var names []string
		for _, st := range list {
			if st.Kind == kind {
				name := st.Name
				if st.Optional {
					name += " (optional)"
				}
				names = append(names, name)
			}
		}
		if len(names) == 0 {
			continue
		}
		title := titles[kind][0]
		if len(names) > 1 {
			title = titles[kind][1]
		}
		out = append(out, title+" "+andList(names))
	}
	return strings.Join(out, ", ")
}

// pathList names settings by where they are written: "inputs.mailHost and
// secrets.SMTP_PASS"; a part as "mail from parts".
func pathList(list []Setting) string {
	var out []string
	for _, st := range list {
		if st.Kind == SettingPart {
			out = append(out, st.Name+" from parts")
			continue
		}
		out = append(out, st.Path)
	}
	return andList(out)
}

func andList(names []string) string {
	switch len(names) {
	case 0:
		return ""
	case 1:
		return names[0]
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// firstSentence is a description's first sentence, for a comment on one
// line.
func firstSentence(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if i := strings.Index(s, ". "); i >= 0 {
		return s[:i+1]
	}
	return s
}
