// Package cluster defines the provider-agnostic description of a local
// Kubernetes cluster and the validation rules that apply to it.
package cluster

import (
	"fmt"
	"regexp"
)

// Provider identifies which backend creates and manages a cluster.
type Provider string

const (
	// ProviderKind runs Kubernetes nodes as Docker containers via kind.
	ProviderKind Provider = "kind"
	// ProviderTalos runs Talos Linux nodes as Docker containers via talosctl.
	ProviderTalos Provider = "talos"
)

// Providers is the ordered list of supported providers, used by the TUI and
// CLI flag validation.
var Providers = []Provider{ProviderKind, ProviderTalos}

// Valid reports whether p is a known provider.
func (p Provider) Valid() bool {
	for _, known := range Providers {
		if p == known {
			return true
		}
	}
	return false
}

// CNI identifies the container network interface to install. CNIDefault keeps
// the provider's built-in CNI (kindnet for kind, Flannel for Talos); the others
// disable the default and install the chosen CNI via Helm.
type CNI string

const (
	CNIDefault CNI = "default"
	CNICilium  CNI = "cilium"
	CNICalico  CNI = "calico"
	CNIKubeOVN CNI = "kube-ovn"
)

// CNIs is the ordered list of selectable CNIs (index 0 is the default).
var CNIs = []CNI{CNIDefault, CNICilium, CNICalico, CNIKubeOVN}

// Valid reports whether c is a known CNI.
func (c CNI) Valid() bool {
	for _, known := range CNIs {
		if c == known {
			return true
		}
	}
	return false
}

// Custom reports whether c requires disabling the provider's default CNI and
// installing a replacement.
func (c CNI) Custom() bool {
	return c != "" && c != CNIDefault
}

// Default values applied when the user does not override them.
const (
	DefaultControlPlanes = 1
	DefaultWorkers       = 0
	DefaultHTTPPort      = 80
	DefaultHTTPSPort     = 443

	// DefaultTalosNodeMemoryGiB is the memory limit of each Talos node when
	// Spec.NodeMemoryGiB is 0.
	DefaultTalosNodeMemoryGiB = 2
	// MaxNodeMemoryGiB bounds NodeMemoryGiB; the Docker host must have it
	// for every node.
	MaxNodeMemoryGiB = 32
)

// NodeMemoryChoices are the sizes the create form offers (GiB, smallest =
// the default).
var NodeMemoryChoices = []int{2, 3, 4, 6, 8, 12, 16}

// namePattern matches a valid cluster name: lowercase alphanumerics and dashes,
// starting and ending with an alphanumeric. This is the intersection of what
// kind and talos (and Docker container names) accept.
var namePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// Spec is a provider-agnostic description of a cluster to create.
type Spec struct {
	Name          string
	Provider      Provider
	ControlPlanes int
	Workers       int

	// K8sVersion is the desired Kubernetes version. When empty the provider
	// picks its own sensible default.
	K8sVersion string

	// NodeMemoryGiB is the memory limit of every node (control planes and
	// workers). Talos only — its nodes are capped, kind's share the host's
	// memory. 0 means DefaultTalosNodeMemoryGiB.
	NodeMemoryGiB int

	// CNI selects the cluster network plugin. Empty or CNIDefault keeps the
	// provider's built-in CNI.
	CNI CNI

	// HTTPPort and HTTPSPort are the host ports published to the gateway's
	// NodePorts (GatewayHTTPNodePort/GatewayHTTPSNodePort) on the first
	// control-plane node. Unused when Exposure is off.
	HTTPPort  int
	HTTPSPort int

	// Exposure controls whether services can be reached from the host and how
	// (Gateway API controller, channel, certificates).
	Exposure Exposure

	// Apps are catalog applications to install once the cluster is up.
	Apps []AppRequest

	// Profile sizes the apps: throwaway testing (dev) or closer to how they
	// would run for real (production). Empty means ProfileDev.
	Profile Profile

	// CACerts are extra PEM files with CA certificates the nodes should trust,
	// e.g. the root CA of a TLS-intercepting corporate proxy. Certificates in
	// ~/.k8slocalcli/ca-certificates are added automatically.
	CACerts []string
}

// DefaultSpec returns a Spec pre-populated with sensible defaults.
func DefaultSpec() Spec {
	return Spec{
		Provider:      ProviderKind,
		ControlPlanes: DefaultControlPlanes,
		Workers:       DefaultWorkers,
		CNI:           CNIDefault,
		HTTPPort:      DefaultHTTPPort,
		HTTPSPort:     DefaultHTTPSPort,
		Exposure:      DefaultExposure(),
		Profile:       ProfileDev,
	}
}

// Validate checks that the Spec describes a creatable cluster, returning a
// human-readable error describing the first problem found.
func (s Spec) Validate() error {
	if s.Name == "" {
		return fmt.Errorf("cluster name cannot be empty")
	}
	if len(s.Name) > 63 {
		return fmt.Errorf("cluster name %q is too long (max 63 characters)", s.Name)
	}
	if !namePattern.MatchString(s.Name) {
		return fmt.Errorf("cluster name %q is invalid: use lowercase letters, digits and dashes, starting and ending with a letter or digit", s.Name)
	}
	if !s.Provider.Valid() {
		return fmt.Errorf("unknown provider %q (supported: kind, talos)", s.Provider)
	}
	if s.CNI != "" && !s.CNI.Valid() {
		return fmt.Errorf("unknown CNI %q (supported: default, cilium, calico, kube-ovn)", s.CNI)
	}
	if s.ControlPlanes < 1 {
		return fmt.Errorf("at least one control plane is required")
	}
	if s.Workers < 0 {
		return fmt.Errorf("worker count cannot be negative")
	}
	if s.NodeMemoryGiB != 0 {
		if s.Provider != ProviderTalos {
			return fmt.Errorf("node memory can only be set for talos: %s nodes are not memory-limited and use what the Docker host has", s.Provider)
		}
		if s.NodeMemoryGiB < DefaultTalosNodeMemoryGiB || s.NodeMemoryGiB > MaxNodeMemoryGiB {
			return fmt.Errorf("node memory %d GiB is out of range (%d-%d)", s.NodeMemoryGiB, DefaultTalosNodeMemoryGiB, MaxNodeMemoryGiB)
		}
	}
	if s.Exposure.Enabled {
		if s.HTTPPort < 1 || s.HTTPPort > 65535 {
			return fmt.Errorf("http port %d is out of range", s.HTTPPort)
		}
		if s.HTTPSPort < 1 || s.HTTPSPort > 65535 {
			return fmt.Errorf("https port %d is out of range", s.HTTPSPort)
		}
		if s.HTTPPort == s.HTTPSPort {
			return fmt.Errorf("http and https host ports must differ (both %d)", s.HTTPPort)
		}
	}
	if err := s.Exposure.Validate(); err != nil {
		return err
	}
	if s.Profile != "" && !s.Profile.Valid() {
		return fmt.Errorf("unknown profile %q (supported: %s)", s.Profile, joinValues(Profiles))
	}
	return validateApps(s.Apps)
}
