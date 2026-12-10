package main

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform"
)

// The review leads with its answer, in a few plain lines a first-time user
// reads before pressing Apply: what it deploys, where it runs, what it
// creates or changes and whether anything in it is risky, and what it
// costs when that is known. The rest stays behind details: the chart
// values, grouped by where each comes from; everything else it sets up, in
// words; the images; and what `differently diff` prints.

// consoleStackReview is the review of one stack, worked out from what diff read.
type consoleStackReview struct {
	// Answer is what applying does, one line each.
	Answer []consoleReviewLine `json:"answer"`
	// SettingsTitle names the settings: those a first install sets, or
	// those an update changes.
	SettingsTitle string               `json:"settingsTitle"`
	Settings      []consoleReviewGroup `json:"settings"`
	// Also is everything else applying sets up, in words.
	Also []string `json:"also"`
	// Images says in one line how the images are deployed.
	Images string `json:"images,omitempty"`
	// Apply says what the Apply button does.
	Apply string `json:"apply"`
}

// consoleReviewLine is one line of the answer, with why in a few words.
type consoleReviewLine struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Text  string `json:"text"`
	Why   string `json:"why,omitempty"`
	Warn  bool   `json:"warn,omitempty"`
}

// consoleReviewGroup is the settings from one place: the person's answers,
// the profile, the chart's description, Differently.
type consoleReviewGroup struct {
	Title string                 `json:"title"`
	Items []consoleReviewSetting `json:"items"`
}

// consoleReviewSetting is one chart value in words, with its key.
type consoleReviewSetting struct {
	Label string `json:"label"`
	// Value is the value set, or "old → new" for a change.
	Value string `json:"value"`
	// Key is the chart value's path, as diff prints it.
	Key string `json:"key"`
	// From names the input it comes from, when it does.
	From string `json:"from,omitempty"`
}

// The groups, in the order a person reads them.
var reviewGroupOrder = []string{
	"From your answers", "From its public address", "From the profile", "From an optional part",
	"Set by the chart's description", "From the stack's values in the setup file", "From your values files",
	"From the services' connections", "Set by Differently to connect it", "No longer set",
}

// reviewOf is the review of a planned stack. It reads only what diff read.
func reviewOf(item *planned) *consoleStackReview {
	w := item.work
	if w == nil || w.dep == nil || item.Action == actBlocked {
		return nil
	}
	r := &consoleStackReview{Settings: []consoleReviewGroup{}, Also: []string{}}
	first := w.installed == ""
	chartName := w.chartName
	if chartName == "" {
		chartName = w.name
	}

	// The lines diff printed, sorted: the chart values go to the settings,
	// what the answer already says is left out, the rest is said in words.
	groups := map[string][]consoleReviewSetting{}
	settings, versionChange := 0, ""
	for _, line := range item.Details {
		switch {
		case strings.HasPrefix(line, "values."):
			if s, group, ok := reviewSetting(w, line); ok {
				groups[group] = append(groups[group], s)
				settings++
			}
		case strings.HasPrefix(line, "version: "):
			versionChange = strings.TrimPrefix(line, "version: ")
		default:
			if also := reviewAlso(w, line, first); also != "" {
				r.Also = append(r.Also, also)
			}
		}
	}
	for _, title := range reviewGroupOrder {
		if items := groups[title]; len(items) > 0 {
			r.Settings = append(r.Settings, consoleReviewGroup{Title: title, Items: items})
		}
	}

	// What it deploys, and the size the profile gives it.
	deploys := consoleReviewLine{ID: "deploys", Title: "What it deploys", Why: reviewSize(w.dep)}
	switch {
	case first:
		deploys.Text = fmt.Sprintf("%s %s, a first install", chartName, w.chartVersion)
	case versionChange != "":
		deploys.Text = fmt.Sprintf("%s %s, an update", chartName, versionChange)
	default:
		deploys.Text = fmt.Sprintf("%s %s, as it runs now", chartName, w.chartVersion)
	}
	r.Answer = append(r.Answer, deploys)

	// Where it runs: the project page's words for the same rules.
	ro := runsOnOf(w.choice, manifest.PlatformStack(w.m, w.stack), platformBuilt)
	runs := consoleReviewLine{ID: "runs", Title: "Where it runs", Text: ro.Title, Why: ro.Why}
	if joins := joinsWords(w.m, w.stack, w.choice.Platform); joins != "" && !ro.Refused {
		runs.Text += ", " + joins
	}
	r.Answer = append(r.Answer, runs)

	// What it creates or changes, and whether any of it is risky.
	irreversible := 0
	for _, line := range item.Details {
		if strings.HasPrefix(line, "before you apply: ") || (strings.HasPrefix(line, "migration: ") && strings.Contains(line, "cannot be undone")) {
			irreversible++
		}
	}
	change := consoleReviewLine{ID: "changes"}
	if first {
		change.Title = "What it creates"
		change.Text = reviewCreates(w)
		change.Why = "Nothing of it exists yet, so nothing is replaced."
	} else {
		change.Title = "What it changes"
		var parts []string
		if versionChange != "" {
			parts = append(parts, "the version")
		}
		if settings > 0 {
			parts = append(parts, plural(settings, "setting", "settings"))
		}
		if n := len(r.Also); n > 0 {
			parts = append(parts, plural(n, "other change", "other changes"))
		}
		change.Text = capitalizeFirst(reviewList(parts))
		if len(parts) == 0 {
			change.Text = "Nothing it runs, only what Differently keeps beside it"
		}
		if len(item.Downtime) == 0 {
			change.Why = "It needs no downtime."
		}
	}
	if irreversible > 0 {
		change.Warn = true
		change.Why = strings.TrimSpace(change.Why + " " + fmt.Sprintf("%s cannot be undone. Read below before you apply.", plural(irreversible, "step", "steps")))
	}
	r.Answer = append(r.Answer, change)

	// What it costs: the cloud's own services are billed while they exist.
	if billed := reviewBilled(w); billed != "" {
		r.Answer = append(r.Answer, consoleReviewLine{ID: "cost", Title: "What it costs", Text: billed})
	}

	if n := len(item.Images); n > 0 {
		r.Images = plural(n, "image", "images") + ", deployed by digest"
		if w.onCluster() {
			r.Images = plural(n, "image", "images") + ", checked by digest right before it deploys"
		}
	}
	r.SettingsTitle = "Settings it sets"
	if !first {
		r.SettingsTitle = "Settings it changes"
	}
	switch {
	case first:
		r.Apply = fmt.Sprintf("Apply installs %s %s as reviewed here, and nothing else in the setup file.", chartName, w.chartVersion)
	default:
		r.Apply = fmt.Sprintf("Apply makes these changes to %s, and nothing else in the setup file.", w.name)
	}
	return r
}

// reviewSize is the size the stack is deployed at, in words.
func reviewSize(d *chart.Deployment) string {
	size := "The chart's default size."
	switch d.Profile {
	case "":
	case "evaluation":
		size = "The evaluation profile, for trying it out."
	default:
		size = "The " + d.Profile + " profile."
	}
	if len(d.Parts) > 0 {
		size = strings.TrimSuffix(size, ".") + ", with " + reviewList(d.Parts) + "."
	}
	return size
}

// reviewCreates says what a first install creates: the application, and
// each service it is given that did not exist.
func reviewCreates(w *stackWork) string {
	beside := "beside it"
	if w.onCluster() {
		beside = "in its cluster"
	}
	products := map[string]string{}
	if w.needs != nil {
		for _, n := range w.needs.res.Needs {
			products[n.Role] = n.Product
		}
	}
	var made []string
	for _, n := range w.dep.Needs {
		what := strings.TrimSpace(reviewNeedWord(n.Type) + " " + n.Version)
		switch n.How {
		case chart.Managed:
			s := "the cloud's own " + what
			if p := products[n.Name]; p != "" {
				s += " (" + p + ")"
			}
			made = append(made, s)
		case chart.Container:
			made = append(made, what+" in a container "+beside+", for trying it out, with no backups")
		}
	}
	if len(made) == 0 {
		return "The application"
	}
	return "The application, with " + reviewList(made)
}

// reviewBilled names what the cloud bills for this stack while it exists:
// its managed services. "" when the stack makes none.
func reviewBilled(w *stackWork) string {
	if w.needs == nil {
		return ""
	}
	var products []string
	for _, n := range w.needs.res.Needs {
		if n.Provider == "managed" && n.Product != "" {
			products = append(products, n.Product)
		}
	}
	if len(products) == 0 {
		return ""
	}
	cloud := platform.CloudTitle(w.m.Targets[w.stack.Target].Cloud)
	return fmt.Sprintf("%s, billed by %s while it exists", reviewList(products), cloud)
}

// reviewNeedWord is a need's type as the review says it.
func reviewNeedWord(t string) string {
	if w, ok := reviewNeedWords[t]; ok {
		return w
	}
	return t
}

var reviewNeedWords = map[string]string{
	"mysql": "MySQL", "postgres": "PostgreSQL", "redis": "Redis", "objectStorage": "object storage", "sandboxes": "sandboxes",
}

// reviewSetting reads one chart value line of diff: "values.K = V" on a
// first install, "values.K: A → B" on an update.
func reviewSetting(w *stackWork, line string) (consoleReviewSetting, string, bool) {
	rest := strings.TrimPrefix(line, "values.")
	key, value, ok := strings.Cut(rest, " = ")
	if !ok {
		if key, value, ok = strings.Cut(rest, ": "); !ok {
			return consoleReviewSetting{}, "", false
		}
	}
	s := consoleReviewSetting{Label: chartValueLabel(key), Value: value, Key: "values." + key}
	group := "Set by the chart's description"
	use := valueUse(w.dep, key)
	switch {
	case value == "(from the need, read at apply)":
		group, s.Value = "From the services' connections", "read when it is applied"
	case strings.HasSuffix(value, "→ (unset)") && use == nil:
		group = "No longer set"
	case use == nil:
		if len(w.files) > 0 {
			group = "From your values files"
		}
	case use.From == "Differently":
		group = "Set by Differently to connect it"
	case use.From == "the setup file":
		group = "From the stack's values in the setup file"
	case use.Need != "":
		group = "From the services' connections"
	default:
		src := layerSource(w.desc, use.From, key)
		switch {
		case src.Input != "":
			group, s.From = "From your answers", src.Input
		case src.Address != "":
			group = "From its public address"
		case strings.HasPrefix(use.From, "profile "):
			group = "From the profile"
		case strings.HasPrefix(use.From, "part "):
			group = "From an optional part"
		}
	}
	return s, group, true
}

// valueUse is how the deployment sets a chart value, nil when it does not.
func valueUse(d *chart.Deployment, path string) *chart.ValueUse {
	for i := range d.Values {
		if d.Values[i].Path == path {
			return &d.Values[i]
		}
	}
	return nil
}

// layerSource is what the description says a value is, in the layer the
// deployment took it from.
func layerSource(d *chart.Description, from, path string) chart.Source {
	if d == nil {
		return chart.Source{}
	}
	switch {
	case strings.HasPrefix(from, "profile "):
		return d.Profiles[strings.TrimPrefix(from, "profile ")].Values[path]
	case strings.HasPrefix(from, "part "):
		return d.Parts[strings.TrimPrefix(from, "part ")].Values[path]
	}
	return d.Values[path]
}

// chartValueLabel says a chart value's key in words: its last name, after the
// one before it when that says what it belongs to.
func chartValueLabel(key string) string {
	names := strings.Split(key, ".")
	last := keyWords(names[len(names)-1])
	if len(names) < 2 {
		return capitalizeFirst(last)
	}
	parent := names[len(names)-2]
	if parent == "config" || parent == "values" {
		return capitalizeFirst(last)
	}
	return capitalizeFirst(keyWords(parent)) + ": " + last
}

// keyWords splits a camelCase or snake_case name into lower-case words,
// keeping the short forms people write in capitals.
func keyWords(name string) string {
	var out []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			out = append(out, string(cur))
			cur = nil
		}
	}
	runes := []rune(name)
	for i, c := range runes {
		switch {
		case c == '_' || c == '-':
			flush()
			continue
		case unicode.IsUpper(c) && len(cur) > 0:
			// A new word starts after a lower-case letter or a digit
			// ("publicUrl"), or at the last capital of a run followed by
			// lower case ("HTTPServer"), but not at a plural's s ("IDs").
			prev := runes[i-1]
			pluralS := i+2 == len(runes) && runes[i+1] == 's'
			if unicode.IsLower(prev) || unicode.IsDigit(prev) || (i+1 < len(runes) && unicode.IsLower(runes[i+1]) && !pluralS) {
				flush()
			}
		}
		cur = append(cur, unicode.ToLower(c))
	}
	flush()
	for i, w := range out {
		if up, ok := keyShortForms[w]; ok {
			out[i] = up
		}
	}
	return strings.Join(out, " ")
}

var keyShortForms = map[string]string{
	"url": "URL", "urls": "URLs", "api": "API", "cors": "CORS", "mcp": "MCP", "id": "ID", "ids": "IDs",
	"tls": "TLS", "dns": "DNS", "http": "HTTP", "https": "HTTPS", "smtp": "SMTP", "oidc": "OIDC", "sso": "SSO",
}

func capitalizeFirst(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	if unicode.IsLower(r[0]) {
		r[0] = unicode.ToUpper(r[0])
	}
	return string(r)
}

// reviewAlso says one of diff's other lines in words for the details, or
// "" when the answer already says it or the images list shows it.
func reviewAlso(w *stackWork, line string, first bool) string {
	needs := map[string]bool{}
	for _, n := range w.dep.Needs {
		needs[n.Name] = true
	}
	name, rest, _ := strings.Cut(line, ": ")
	switch {
	case strings.HasPrefix(line, "runs on: "):
		return ""
	case first && strings.HasPrefix(line, "chart "):
		return ""
	case first && (strings.HasPrefix(line, "profile ") || strings.HasPrefix(line, "the chart's default size")):
		return ""
	case first && needs[name]:
		return ""
	case strings.HasPrefix(line, "image ") && strings.Contains(line, " today; "):
		return ""
	case strings.HasPrefix(line, "image pull Secret "):
		host := w.stack.RegistryHost()
		if strings.Contains(rest, "changed") {
			return "The sign-in to " + host + " changed, so the new registry credentials are written"
		}
		return "Signs in to " + host + " with the registry credentials (registry.username and registry.password)"
	case strings.HasPrefix(line, "Secret ") && strings.Contains(rest, " keys ("):
		// "Secret NAME: 6 keys (4 generated once and kept, …)"
		count, kinds, _ := strings.Cut(rest, " keys (")
		return count + " secret keys: " + strings.TrimSuffix(kinds, ")")
	}
	return capitalizeFirst(line)
}

// reviewList joins words as a sentence does: "a", "a and b", "a, b and c".
func reviewList(items []string) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}
