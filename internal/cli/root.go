// Package cli wires the cobra command tree for k8slocalcli.
package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/rogerwesterbo/k8slocalcli/internal/apps"
	"github.com/rogerwesterbo/k8slocalcli/internal/cluster"
	"github.com/rogerwesterbo/k8slocalcli/internal/engine"
	"github.com/rogerwesterbo/k8slocalcli/internal/progress"
	"github.com/rogerwesterbo/k8slocalcli/internal/provider"
	"github.com/rogerwesterbo/k8slocalcli/internal/runner"
	"github.com/rogerwesterbo/k8slocalcli/internal/tui"
)

// version is set via -ldflags at build time.
var version = "dev"

// verbose (--verbose) streams every command's output instead of showing
// spinners.
var verbose bool

// newReporter shows spinners only on an interactive terminal and without
// --verbose; otherwise output streams as plain logs.
func newReporter(out io.Writer) *progress.Reporter {
	live, width := false, 0
	if f, ok := out.(*os.File); ok && !verbose {
		live, width = progress.Terminal(f)
	}
	return progress.New(out, live, width)
}

// Execute builds and runs the root command.
func Execute(ctx context.Context) error {
	root := newRootCmd()
	// talosctl ignores Docker CLI contexts; point it (and every other child
	// process) at the daemon the docker CLI is using.
	runner.EnsureDockerHost(ctx)
	// Before handing off to cobra, see if this invocation targets an external
	// k8slocalcli-* plugin on PATH; if so, exec it instead.
	if handled, err := maybeDispatchPlugin(root); handled {
		return err
	}
	pendingNotice := startUpdateCheck(ctx, os.Args[1:])
	err := root.ExecuteContext(ctx)
	printUpdateNotice(os.Stderr, pendingNotice())
	return err
}

func newRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:   "k8slocalcli",
		Short: "Create local Kubernetes clusters in Docker with kind or talos",
		Long: "k8slocalcli spins up local Kubernetes clusters whose nodes run as Docker\n" +
			"containers, using either kind or Talos Linux as the provider.\n\n" +
			"Run `k8slocalcli create` with no flags for an interactive TUI.",
		SilenceUsage:  true,
		SilenceErrors: true,
		Version:       version,
	}
	root.PersistentFlags().BoolVarP(&verbose, "verbose", "v", false, "show the full output of every command instead of progress spinners")
	root.AddCommand(newCreateCmd(), newListCmd(), newDeleteCmd(), newKubeconfigCmd(), newInfoCmd(), newAppCmd(), newPluginCmd(), newUpgradeCmd())
	return root
}

func newCreateCmd() *cobra.Command {
	spec := cluster.DefaultSpec()
	var assumeYes bool
	var values map[string]map[string]any

	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a cluster (interactive TUI when no --name is given)",
		Long: "Create a local Kubernetes cluster.\n\n" +
			"With no --name flag an interactive TUI asks for the provider, name,\n" +
			"and node counts. Pass --name to run non-interactively from flags.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			interactive := spec.Name == ""
			if interactive {
				ctx := cmd.Context()
				versions := map[cluster.Provider][]string{}
				for _, p := range provider.All() {
					versions[p.Name()] = p.KubernetesVersions(ctx)
				}
				res, err := tui.Run(spec, versions, hostUnavailable(ctx))
				if err != nil {
					return err
				}
				if !res.Confirmed {
					fmt.Fprintln(cmd.OutOrStdout(), "Cancelled.")
					return nil
				}
				spec = res.Spec
			}
			return runCreate(cmd.Context(), spec, values, newPrompter(cmd.OutOrStdout(), assumeYes), cmd.OutOrStdout())
		},
	}

	flags := cmd.Flags()
	flags.StringVar(&spec.Name, "name", "", "cluster name (omit for interactive TUI)")
	providerFlag := flags.String("provider", string(spec.Provider), "provider: kind or talos")
	flags.IntVar(&spec.ControlPlanes, "control-planes", spec.ControlPlanes, "number of control plane nodes")
	flags.IntVar(&spec.Workers, "workers", spec.Workers, "number of worker nodes")
	flags.IntVar(&spec.NodeMemoryGiB, "node-memory", 0, fmt.Sprintf("memory per node in GiB, talos only (default %d; kind nodes use the host's memory)", cluster.DefaultTalosNodeMemoryGiB))
	flags.StringVar(&spec.K8sVersion, "k8s-version", "", "Kubernetes version (default: provider's newest)")
	cniFlag := flags.String("cni", string(spec.CNI), "CNI: default, cilium, calico or kube-ovn")
	flags.BoolVar(&spec.Exposure.Enabled, "expose", spec.Exposure.Enabled, "publish gateway ports so services can be reached from this machine (cannot be enabled after creation)")
	flags.IntVar(&spec.HTTPPort, "http-port", spec.HTTPPort, "host port for the gateway's HTTP listener")
	flags.IntVar(&spec.HTTPSPort, "https-port", spec.HTTPSPort, "host port for the gateway's HTTPS listener")
	controllerFlag := flags.String("gateway-controller", string(spec.Exposure.Controller), "Gateway API implementation: envoy")
	gatewayMethodFlag := flags.String("gateway-method", string(spec.Exposure.ControllerMethod), "install the gateway controller via helm or manifest")
	channelFlag := flags.String("gateway-channel", string(spec.Exposure.Channel), "Gateway API CRD channel: standard or experimental")
	tlsFlag := flags.String("tls", string(spec.Exposure.TLS), "HTTPS certificates: self-signed, or verified (cert-manager + a local CA trusted by this machine)")
	certManagerMethodFlag := flags.String("cert-manager-method", string(spec.Exposure.CertManagerMethod), "install cert-manager via helm or manifest (with --tls verified)")
	valuesFlags := flags.StringArray("values", nil, "chart values for an app, merged over k8slocalcli's: <app>=<file.yaml>; repeatable")
	presetFlags := flags.StringArray("preset", nil, "install a preset bundle of apps, e.g. observability; repeatable (list: k8slocalcli app list)")
	profileFlag := flags.String("profile", string(spec.Profile), "app sizing: dev (testing) or production (near-production: replicas, persistence)")
	appFlags := flags.StringArray("app", nil, "install an app: name[:method][=hostname], e.g. argocd, argocd:manifest=cd.localtest.me; repeatable (list: k8slocalcli app list)")
	flags.StringArrayVar(&spec.CACerts, "ca-cert", nil, "extra CA certificate (PEM file) for the nodes to trust, e.g. a corporate proxy root CA; repeatable. Files in ~/.k8slocalcli/ca-certificates are always added")
	flags.BoolVarP(&assumeYes, "yes", "y", false, "answer yes to prompts (replace an existing cluster or remove leftovers of the same name)")

	cmd.PreRunE = func(_ *cobra.Command, _ []string) error {
		spec.Provider = cluster.Provider(*providerFlag)
		spec.CNI = cluster.CNI(*cniFlag)
		spec.Exposure.Controller = cluster.GatewayController(*controllerFlag)
		spec.Exposure.ControllerMethod = cluster.InstallMethod(*gatewayMethodFlag)
		spec.Exposure.Channel = cluster.GatewayChannel(*channelFlag)
		spec.Exposure.TLS = cluster.TLSMode(*tlsFlag)
		spec.Exposure.CertManagerMethod = cluster.InstallMethod(*certManagerMethodFlag)
		spec.Profile = cluster.Profile(*profileFlag)
		var err error
		spec.Apps, values, err = apps.ParseSelection(*appFlags, *presetFlags, *valuesFlags)
		return err
	}

	return cmd
}

func runCreate(ctx context.Context, spec cluster.Spec, values map[string]map[string]any, ask *prompter, out io.Writer) error {
	if err := spec.Validate(); err != nil {
		return err
	}
	// The exposure setup installs some apps itself (cert-manager for verified
	// HTTPS); a conflicting request must fail before anything is built.
	kept, provided, err := apps.WithoutExposureApps(spec.Exposure, spec.Apps)
	if err != nil {
		return err
	}
	spec.Apps = kept
	for _, a := range provided {
		fmt.Fprintf(out, "ℹ️  %s comes with %s (installed via %s), so it is not installed a second time\n", a.Name, a.Reason, a.Method)
	}
	if err := refuseUnavailableApps(spec.Apps, hostUnavailable(ctx)); err != nil {
		return err
	}

	p, err := provider.Get(spec.Provider)
	if err != nil {
		return err
	}
	if err := p.CheckPrerequisites(); err != nil {
		return err
	}
	// kubectl/helm are only used after the cluster exists; check now so a
	// fresh machine does not end up with a half-configured cluster.
	if err := apps.MissingTools(spec); err != nil {
		return err
	}

	// Shown before anything is created: these choices are fixed for the life
	// of the cluster.
	for _, w := range spec.Warnings() {
		fmt.Fprintf(out, "⚠️  %s\n", w)
	}

	if err := clearExisting(ctx, p, spec, ask, out); err != nil {
		return err
	}

	// Resolved before Create because both providers publish the ingress ports on
	// their first node: kind would otherwise pull the node image and start every
	// node before Docker rejects the port bind, then roll the cluster back. This
	// is what lets a second cluster be created without passing port flags.
	if err := provider.ResolveHostPorts(ctx, &spec, out); err != nil {
		return err
	}

	if err := p.Create(ctx, spec, out); err != nil {
		return err
	}

	env := newEnv(localTarget(ctx, p, spec.Name, spec.CACerts), out, ask)
	env.Profile = spec.Profile
	env.Values = values
	if err := apps.SetupExposure(ctx, env, spec.Exposure); err != nil {
		return fmt.Errorf("cluster %q is running, but setting up host exposure failed: %w", spec.Name, err)
	}
	if err := apps.InstallAll(ctx, env, spec.Apps); err != nil {
		names := make([]string, len(spec.Apps))
		for i, a := range spec.Apps {
			names[i] = a.Name
		}
		return fmt.Errorf("cluster %q is running, but %w\nretry with: k8slocalcli app install %s --cluster %s --profile %s",
			spec.Name, err, strings.Join(names, " "), spec.Name, spec.Profile.OrDefault())
	}

	fmt.Fprintf(out, "\nkubectl context: %s\n", p.Context(spec.Name))
	fmt.Fprintf(out, "Try: kubectl --context %s get nodes\n", p.Context(spec.Name))
	fmt.Fprintf(out, "Kubeconfig: k8slocalcli kubeconfig %s --output %s.kubeconfig\n", spec.Name, spec.Name)
	fmt.Fprintf(out, "URLs and credentials, any time: k8slocalcli info %s\n", spec.Name)
	return nil
}

func newListCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List local clusters from all providers",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()

			type row struct{ provider, name, context string }
			var rows []row
			for _, p := range provider.All() {
				clusters, err := p.List(ctx)
				if err != nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "warning: listing %s clusters: %v\n", p.Name(), err)
					continue
				}
				for _, c := range clusters {
					rows = append(rows, row{string(p.Name()), c, p.Context(c)})
				}
			}

			if len(rows) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "No local clusters found.")
				return nil
			}

			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 3, ' ', 0)
			fmt.Fprintln(tw, "PROVIDER\tCLUSTER\tCONTEXT")
			for _, r := range rows {
				fmt.Fprintf(tw, "%s\t%s\t%s\n", r.provider, r.name, r.context)
			}
			return tw.Flush()
		},
	}
}

func newDeleteCmd() *cobra.Command {
	var providerFlag string

	cmd := &cobra.Command{
		Use:     "delete [name]",
		Aliases: []string{"d", "rm"},
		Short:   "Delete a local cluster (interactive picker when no name is given)",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			out := cmd.OutOrStdout()

			// Name supplied: delete it directly.
			if len(args) == 1 {
				name := args[0]
				p, err := resolveProvider(ctx, name, providerFlag)
				if err != nil {
					return err
				}
				return p.Delete(ctx, name, out)
			}

			// No name: present an interactive picker of existing clusters.
			choices, err := gatherClusters(ctx, providerFlag)
			if err != nil {
				return err
			}
			if len(choices) == 0 {
				fmt.Fprintln(out, "No local clusters found.")
				return nil
			}

			choice, ok, err := tui.SelectClusterToDelete(choices)
			if err != nil {
				return err
			}
			if !ok {
				fmt.Fprintln(out, "Cancelled.")
				return nil
			}

			p, err := provider.Get(choice.Provider)
			if err != nil {
				return err
			}
			return p.Delete(ctx, choice.Name, out)
		},
	}
	cmd.Flags().StringVar(&providerFlag, "provider", "", "provider of the cluster (auto-detected if omitted)")
	return cmd
}

// gatherClusters lists every cluster across providers (or a single provider when
// explicit is set) as selectable picker choices.
func gatherClusters(ctx context.Context, explicit string) ([]tui.ClusterChoice, error) {
	providers := provider.All()
	if explicit != "" {
		pv := cluster.Provider(explicit)
		if !pv.Valid() {
			return nil, fmt.Errorf("unknown provider %q", explicit)
		}
		p, err := provider.Get(pv)
		if err != nil {
			return nil, err
		}
		providers = []provider.Provider{p}
	}

	var choices []tui.ClusterChoice
	for _, p := range providers {
		names, err := p.List(ctx)
		if err != nil {
			continue
		}
		for _, n := range names {
			choices = append(choices, tui.ClusterChoice{Provider: p.Name(), Name: n})
		}
	}
	return choices, nil
}

// resolveProvider finds which provider owns a cluster, honouring an explicit
// --provider flag when given.
func resolveProvider(ctx context.Context, name, explicit string) (provider.Provider, error) {
	if explicit != "" {
		pv := cluster.Provider(explicit)
		if !pv.Valid() {
			return nil, fmt.Errorf("unknown provider %q", explicit)
		}
		return provider.Get(pv)
	}
	for _, p := range provider.All() {
		exists, err := p.Exists(ctx, name)
		if err != nil {
			continue
		}
		if exists {
			return p, nil
		}
	}
	return nil, fmt.Errorf("no cluster named %q found in any provider (use --provider to force)", name)
}

// clearExisting makes sure nothing with spec.Name stands in the way of
// creating it. An existing cluster is only replaced after an explicit yes
// (default no); leftovers of an earlier failed attempt are removed after a
// confirmation that defaults to yes. Both are cleaned up with Provider.Delete.
func clearExisting(ctx context.Context, p provider.Provider, spec cluster.Spec, ask *prompter, out io.Writer) error {
	exists, err := p.Exists(ctx, spec.Name)
	if err != nil {
		return fmt.Errorf("checking for existing cluster: %w", err)
	}
	if exists {
		ok, err := ask.confirm(fmt.Sprintf("⚠️  A %s cluster named %q already exists. Delete it and create a new one?", spec.Provider, spec.Name), false)
		if err != nil || !ok {
			return fmt.Errorf("a %s cluster named %q already exists; delete it first, choose another name, or pass --yes to replace it", spec.Provider, spec.Name)
		}
		return p.Delete(ctx, spec.Name, out)
	}

	lc, ok := p.(provider.LeftoverChecker)
	if !ok {
		return nil
	}
	left := lc.Leftovers(ctx, spec.Name)
	if len(left) == 0 {
		return nil
	}
	fmt.Fprintf(out, "🧹 Found leftovers from an earlier %s cluster %q:\n", spec.Provider, spec.Name)
	for _, l := range left {
		fmt.Fprintf(out, "   - %s\n", l)
	}
	ok, err = ask.confirm("Remove them and continue?", true)
	if err != nil || !ok {
		return fmt.Errorf("leftovers of %s cluster %q block creation; run `k8slocalcli delete %s --provider %s` or pass --yes", spec.Provider, spec.Name, spec.Name, spec.Provider)
	}
	return p.Delete(ctx, spec.Name, out)
}

// hostUnavailable is apps.Unavailable for a cluster about to be created on
// this machine: its nodes will be containers on the engine's host, with its
// CPU architecture and kernel. Nil when the engine cannot be asked; creating
// the cluster reports that itself.
func hostUnavailable(ctx context.Context) map[string]string {
	arch, kernel, err := engine.Current().Host(ctx)
	if err != nil || arch == "" {
		return nil
	}
	return apps.Unavailable([]apps.Node{{Arch: arch, Kernel: kernel}}, false)
}

// refuseUnavailableApps fails when a requested app, or one it depends on,
// cannot work on this machine, so create stops before building a cluster
// that the app would only fail on. Plan errors are left to the install.
func refuseUnavailableApps(reqs []cluster.AppRequest, unavailable map[string]string) error {
	plan, _, err := apps.Plan(reqs)
	if err != nil {
		return nil
	}
	for _, r := range plan {
		if reason := unavailable[r.Name]; reason != "" {
			return fmt.Errorf("%s cannot work on this machine, so the cluster was not created: %s", r.Name, reason)
		}
	}
	return nil
}
