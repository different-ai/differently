package chart

// StackEgress selects the source pods of a Kubernetes egress policy.
// Empty Allow isolates them without adding any permitted destination.
type StackEgress struct {
	Scope     string              `json:"scope"`
	PodLabels map[string]string   `json:"podLabels,omitempty"`
	Allow     []EgressDestination `json:"allow,omitempty"`
}

// EgressDestination permits one port on either an external CIDR or pods
// in a named namespace. Kubernetes namespace and pod selectors intersect.
type EgressDestination struct {
	CIDR      string            `json:"cidr,omitempty"`
	Namespace string            `json:"namespace,omitempty"`
	PodLabels map[string]string `json:"podLabels,omitempty"`
	Port      int               `json:"port"`
	Protocol  string            `json:"protocol,omitempty"`
}
