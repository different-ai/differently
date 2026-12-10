package chart

import (
	"reflect"
	"strings"
	"testing"
)

// mailBefore and mailAfter are a chart's description before and after its
// mail part traded four inputs and a password for one URL, as OpenWork's
// did between 0.18.78 and 0.18.79. Nothing here is OpenWork's own: the
// comparison reads any two descriptions.
const mailBefore = `release: app
secret:
  value: secret.existingSecret
  keys:
    SESSION_SECRET: {generate: 32-bytes, rotate: restart}
inputs:
  address: {description: The address., example: app.example.com}
parts:
  mail:
    description: The mail server that sends sign-in email.
    inputs:
      mailHost: {description: The mail server's host name., example: smtp.example.com}
      mailPort: {description: The mail server's port., example: "587"}
      mailUser: {description: The user name., example: app}
      mailFrom: {description: The address the email comes from., example: app@example.com}
      mailSecure: {description: Say true for TLS from the first byte., example: "false", optional: true}
    keys:
      SMTP_HOST: {input: mailHost}
      SMTP_PORT: {input: mailPort}
      SMTP_USER: {input: mailUser}
      SMTP_SECURE: {input: mailSecure}
      EMAIL_FROM: {input: mailFrom}
      SMTP_PASS: {description: The password of the mail server.}
update:
  from: ">=0.1.0"
`

const mailAfter = `release: app
secret:
  value: secret.existingSecret
  keys:
    SESSION_SECRET: {generate: 32-bytes, rotate: restart}
inputs:
  address: {description: The address., example: app.example.com}
parts:
  mail:
    description: The mail server that sends sign-in email.
    inputs:
      mailFrom: {description: The address the email comes from., example: app@example.com}
    keys:
      EMAIL_FROM: {input: mailFrom}
      EMAIL_URL: {description: "The mail server as a URL, such as smtp://user:password@smtp.example.com:587. It holds the password."}
update:
  from: ">=0.1.0"
`

const mailStack = `release: oci://registry.example.com/charts/app
version: "^0.18.0"
context: lab
profile: evaluation
parts: [mail]
inputs:
  address: app.example.com
  mailHost: smtp.example.com
  mailPort: "587"
  mailUser: app
  mailFrom: app@example.com
secrets:
  SMTP_PASS: env:SMTP_PASS
`

func parsed(t *testing.T, text string) *Description {
	t.Helper()
	d, err := Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func settingNames(list []Setting) []string {
	var out []string
	for _, s := range list {
		out = append(out, s.Kind+" "+s.Name)
	}
	return out
}

// A version that changes its settings is said as the change a person
// makes: what it dropped, what it asks for now, and the edit to the entry,
// read from the two descriptions alone.
func TestCompareSettingsSaysWhatANewVersionDroppedAndAsksFor(t *testing.T) {
	before, after := parsed(t, mailBefore), parsed(t, mailAfter)
	s := stackFrom(t, mailStack)

	// The planner refuses the entry as written, one line per setting.
	problems := after.Plan("app", s, "").Problems
	if len(problems) != 5 {
		t.Fatalf("the new version refuses the old entry with %d problems: %v", len(problems), problems)
	}

	c := CompareSettings(before, after, "0.18.78", "0.18.79", s)
	if got, want := settingNames(c.Dropped), []string{"input mailHost", "input mailPort", "input mailSecure", "input mailUser", "key SMTP_PASS"}; !reflect.DeepEqual(got, want) {
		t.Errorf("dropped %v, want %v", got, want)
	}
	if got, want := settingNames(c.Added), []string{"key EMAIL_URL"}; !reflect.DeepEqual(got, want) {
		t.Errorf("added %v, want %v", got, want)
	}
	if got, want := settingNames(c.Remove), []string{"input mailHost", "input mailPort", "input mailUser", "key SMTP_PASS"}; !reflect.DeepEqual(got, want) {
		t.Errorf("remove %v, want %v (mailSecure is optional and not written)", got, want)
	}
	if got, want := settingNames(c.Give), []string{"key EMAIL_URL"}; !reflect.DeepEqual(got, want) {
		t.Errorf("give %v, want %v", got, want)
	}
	// Every problem the planner gave is a line of the change.
	for _, p := range problems {
		if !c.Explains(p) {
			t.Errorf("the change does not explain %q", p)
		}
	}
	if c.Explains("profile: choose one of evaluation") {
		t.Error("a problem about something else is not explained by the change")
	}

	words := c.Words("app")
	for _, want := range []string{
		"0.18.79 no longer asks for inputs mailHost, mailPort, mailSecure (optional) and mailUser, Secret key SMTP_PASS",
		"0.18.79 now asks for Secret key EMAIL_URL",
		"In the setup file's entry for stack app, remove inputs.mailHost, inputs.mailPort, inputs.mailUser and secrets.SMTP_PASS, and add secrets.EMAIL_URL (a key as a credential reference",
	} {
		if !strings.Contains(words, want) {
			t.Errorf("words lack %q:\n%s", want, words)
		}
	}
	edit := strings.Join(c.Edit("app"), "\n")
	want := `  stacks:
    app:
      inputs:
-       mailHost: …
-       mailPort: …
-       mailUser: …
      secrets:
-       SMTP_PASS: …
+       EMAIL_URL: env:EMAIL_URL   # The mail server as a URL, such as smtp://user:password@smtp.example.com:587.`
	if edit != want {
		t.Errorf("edit:\n%s\nwant:\n%s", edit, want)
	}
	if strings.Contains(edit, "smtp.example.com\n") || strings.Contains(edit, "587\"") {
		t.Error("the edit shows an input's value")
	}

	// The entry written for the new version needs no change, and the new
	// version plans it.
	fixed := stackFrom(t, `release: oci://registry.example.com/charts/app
version: "^0.18.0"
context: lab
profile: evaluation
parts: [mail]
inputs: {address: app.example.com, mailFrom: app@example.com}
secrets: {EMAIL_URL: env:EMAIL_URL}
`)
	if c := CompareSettings(before, after, "0.18.78", "0.18.79", fixed); !c.Empty() || c.Edit("app") != nil {
		t.Errorf("a fitting entry still changes: %+v", c)
	}
	if p := after.Plan("app", fixed, "").Problems; len(p) != 0 {
		t.Errorf("the fixed entry is refused: %v", p)
	}

	// Without the installed description, the edit is still said.
	if c := CompareSettings(nil, after, "", "0.18.79", s); c.From != "" || len(c.Dropped) != 0 || len(c.Remove) != 4 || len(c.Give) != 1 {
		t.Errorf("without the installed description: %+v", c)
	}

	// A part the new version no longer has is removed from parts.
	gone := parsed(t, strings.Replace(mailAfter, "parts:\n  mail:", "parts:\n  email:", 1))
	c = CompareSettings(before, gone, "0.18.78", "0.19.0", s)
	if !strings.Contains(strings.Join(c.Edit("app"), "\n"), "      parts:\n-       - mail") || !strings.Contains(c.Words("app"), "remove mail from parts") {
		t.Errorf("a part that is gone:\n%s\n%s", strings.Join(c.Edit("app"), "\n"), c.Words("app"))
	}
}

// A new version that asks for an input the entry does not give: the
// planner says it is not given, and the edit offers the chart's example.
func TestANewRequiredInputIsNamedWithItsExample(t *testing.T) {
	after := parsed(t, strings.Replace(mailAfter, "    inputs:\n      mailFrom:", "    inputs:\n      region: {description: Where the mail server is, example: eu-west-1}\n      mailFrom:", 1))
	s := stackFrom(t, `release: oci://registry.example.com/charts/app
version: "^0.18.0"
context: lab
profile: evaluation
parts: [mail]
inputs:
  address: app.example.com
  mailFrom: app@example.com
secrets:
  EMAIL_URL: env:EMAIL_URL
`)
	problems := after.Plan("app", s, "").Problems
	if len(problems) != 1 || problems[0] != `inputs.region: not given, and the chart needs it: Where the mail server is. For example: region: "eu-west-1"` {
		t.Fatalf("problems: %q", problems)
	}
	c := CompareSettings(parsed(t, mailAfter), after, "0.18.79", "0.18.80", s)
	if !c.Explains(problems[0]) || len(c.Give) != 1 || c.Give[0].Example != "eu-west-1" {
		t.Fatalf("give %+v", c.Give)
	}
	edit := strings.Join(c.Edit("app"), "\n")
	if !strings.Contains(edit, "      inputs:\n+       region: \"eu-west-1\"   # Where the mail server is") {
		t.Errorf("edit:\n%s", edit)
	}
	if words := c.Words("app"); !strings.Contains(words, "0.18.80 now asks for input region") || !strings.Contains(words, "add inputs.region") {
		t.Errorf("words: %s", words)
	}
}
