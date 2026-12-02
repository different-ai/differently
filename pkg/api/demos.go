package api

// DemoConfig is the installation's provider-neutral versioned gallery.
type DemoConfig struct {
	Version      int                                    `json:"version"`
	Demos        []Demo                                 `json:"demos"`
	Verification map[string]map[string]DemoVerification `json:"verification,omitempty"`
}

// Demo is presentation and launch metadata for one optional entry.
type Demo struct {
	ID                string       `json:"id"`
	Title             string       `json:"title"`
	Description       string       `json:"description,omitempty"`
	Kind              string       `json:"kind"`
	Enabled           bool         `json:"enabled,omitempty"`
	Hidden            bool         `json:"hidden,omitempty"`
	Recommended       bool         `json:"recommended,omitempty"`
	Template          string       `json:"template,omitempty"`
	Profile           string       `json:"profile,omitempty"`
	Resources         *Resources   `json:"resources,omitempty"`
	Capabilities      []string     `json:"capabilities,omitempty"`
	Requirements      []string     `json:"requirements,omitempty"`
	TTLSeconds        int          `json:"ttlSeconds,omitempty"`
	Command           []string     `json:"command,omitempty"`
	ActionLabel       string       `json:"actionLabel,omitempty"`
	UnavailableReason string       `json:"unavailableReason,omitempty"`
	Port              *DemoPort    `json:"port,omitempty"`
	Output            *DemoOutput  `json:"output,omitempty"`
	Handoff           *DemoHandoff `json:"handoff,omitempty"`
}

type DemoPort struct {
	Number int    `json:"number"`
	Path   string `json:"path,omitempty"`
}

type DemoOutput struct {
	Path      string `json:"path"`
	MediaType string `json:"mediaType,omitempty"`
}

type DemoHandoff struct {
	URL          string   `json:"url,omitempty"`
	Instructions string   `json:"instructions,omitempty"`
	Required     []string `json:"required,omitempty"`
	Sample       string   `json:"sample,omitempty"`
}

// DemoVerification binds an operator's runtime proof to the current pool mapping.
type DemoVerification struct {
	Image        string   `json:"image"`
	Requirements []string `json:"requirements"`
	Evidence     string   `json:"evidence,omitempty"`
}

type DemoCatalog struct {
	DemoConfig
	BrowserGateway bool `json:"browserGateway"`
}
