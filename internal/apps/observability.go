package apps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/rogerwesterbo/k8slocalcli/internal/cluster"
)

// kube-prometheus-stack pins: chart 96.11.2 ships Prometheus Operator v0.96.0;
// bump kpsOperatorVersion with the chart (TestImageArchAudit checks they
// match). Avoid charts 93.0.0–93.1.1: their operator v0.95.1 image index
// labels every platform amd64, so arm64 nodes fail with "no match for platform
// in manifest".
const (
	kpsChartVersion    = "96.11.2"
	kpsOperatorVersion = "v0.96.0"
	kpsNamespace       = "monitoring"
	kpsRelease         = "kube-prometheus-stack"
)

var kubePrometheusStackApp = App{
	Name:        "kube-prometheus-stack",
	Aliases:     []string{"prometheus", "kps"},
	Description: "kube-prometheus-stack " + kpsChartVersion + " (Prometheus, Alertmanager, Grafana)",
	Category:    CategoryObservability,
	Namespace:   kpsNamespace,
	Detect:      []string{"deployment/" + kpsRelease + "-operator"},
	Privileged:  true, // node-exporter uses the host network, PID namespace and hostPath
	CRD:         "servicemonitors.monitoring.coreos.com",
	Timeout:     15 * time.Minute,
	Expose: &Expose{
		DefaultHost: "grafana.localtest.me",
		Service:     kpsRelease + "-grafana",
		Port:        80,
		Protocol:    ProtocolHTTP,
		LocalPort:   3000,
	},
	preflight: requireStorageForProduction,
	prepare:   kpsInstallCRDs,
	chart: &helmChart{
		Release:   kpsRelease,
		Chart:     "kube-prometheus-stack",
		Repo:      "https://prometheus-community.github.io/helm-charts",
		Version:   kpsChartVersion,
		Namespace: kpsNamespace,
	},
	values: kpsValues,
	notes: func(ctx context.Context, env *Env, _ string) {
		printCredentials(ctx, env, kpsNamespace, kpsRelease+"-grafana", "admin-user", "admin-password")
		fmt.Fprintf(env.Out, "   Prometheus: kubectl --context %s port-forward -n %s svc/%s-prometheus 9090:9090\n", env.KubeContext, kpsNamespace, kpsRelease)
	},
}

// kpsCRDsURL is the Prometheus Operator's CRD bundle for kpsOperatorVersion.
var kpsCRDsURL = "https://github.com/prometheus-operator/prometheus-operator/releases/download/" + kpsOperatorVersion + "/stripped-down-crds.yaml"

// kpsInstallCRDs installs the operator's CRDs and waits until they are
// Established, before the chart (installed with crds.enabled=false) starts
// the operator. The operator checks once, at startup, which CRDs exist and
// silently disables the controller of any that is not served yet: with Argo
// CD applying CRDs and operator together, a busy API server establishing the
// large prometheuses CRD late left Prometheus never created (Nov 2026).
//
// Earlier Argo CD installs tracked these CRDs as part of the Application;
// that annotation goes, or Argo CD (prune: true) would delete them — and
// every Prometheus with them — now that the chart no longer renders them.
func kpsInstallCRDs(ctx context.Context, env *Env) error {
	if err := env.applyURL(ctx, kpsCRDsURL); err != nil {
		return fmt.Errorf("installing Prometheus Operator CRDs: %w", err)
	}
	if err := env.kubectl(ctx, "wait", "--for=condition=Established", "-f", kpsCRDsURL,
		"--timeout="+remaining(ctx, 5*time.Minute).String()); err != nil {
		return fmt.Errorf("waiting for the Prometheus Operator CRDs to be established: %w", err)
	}
	// A safeguard: Argo CD 3.5 lists the chart's CRDs under the Application
	// but did not annotate them in tests; with label/annotation tracking
	// configured differently, prune would delete them.
	if err := env.kubectl(ctx, "annotate", "-f", kpsCRDsURL, "argocd.argoproj.io/tracking-id-"); err != nil {
		return fmt.Errorf("detaching Prometheus Operator CRDs from Argo CD: %w", err)
	}
	return kpsRestartStaleOperator(ctx, env)
}

// kpsRestartStaleOperator restarts an operator that started before the
// prometheuses CRD was established (an install from before kpsInstallCRDs):
// it runs without its Prometheus controller until restarted.
func kpsRestartStaleOperator(ctx context.Context, env *Env) error {
	established, err := env.kubectlQuiet(ctx, "get", "crd", "prometheuses.monitoring.coreos.com",
		"-o", `jsonpath={.status.conditions[?(@.type=="Established")].lastTransitionTime}`)
	if err != nil {
		return nil
	}
	starts, err := env.kubectlQuiet(ctx, "get", "pods", "-n", kpsNamespace, "-l", "app="+kpsRelease+"-operator",
		"-o", "jsonpath={.items[*].status.startTime}")
	if err != nil || !startedBefore(strings.Fields(starts), strings.TrimSpace(established)) {
		return nil
	}
	fmt.Fprintf(env.Out, "ℹ️  Restarting the Prometheus Operator: it started before its CRDs were ready and is not managing Prometheus\n")
	return env.kubectl(ctx, "rollout", "restart", "deployment/"+kpsRelease+"-operator", "-n", kpsNamespace)
}

// startedBefore reports whether any RFC 3339 start time is before ref.
func startedBefore(starts []string, ref string) bool {
	r, err := time.Parse(time.RFC3339, ref)
	if err != nil {
		return false
	}
	for _, s := range starts {
		if t, err := time.Parse(time.RFC3339, s); err == nil && t.Before(r) {
			return true
		}
	}
	return false
}

func kpsValues(_ context.Context, env *Env, _ string) (map[string]any, error) {
	prometheusSpec := map[string]any{
		"retention": "1d",
		// Pick up ServiceMonitors/PodMonitors/rules from every release, not
		// only ones labelled for this chart.
		"serviceMonitorSelectorNilUsesHelmValues": false,
		"podMonitorSelectorNilUsesHelmValues":     false,
		"ruleSelectorNilUsesHelmValues":           false,
		"probeSelectorNilUsesHelmValues":          false,
	}
	alertmanagerSpec := map[string]any{}
	grafana := map[string]any{}
	if env.production() {
		prometheusSpec["retention"] = "15d"
		prometheusSpec["resources"] = map[string]any{
			"requests": map[string]any{"cpu": "200m", "memory": "1Gi"},
		}
		prometheusSpec["storageSpec"] = pvcTemplate("20Gi")
		alertmanagerSpec["storage"] = pvcTemplate("2Gi")
		grafana["persistence"] = map[string]any{"enabled": true, "size": "5Gi"}
	}
	values := map[string]any{
		"crds":         map[string]any{"enabled": false}, // kpsInstallCRDs owns them
		"prometheus":   map[string]any{"prometheusSpec": prometheusSpec},
		"alertmanager": map[string]any{"alertmanagerSpec": alertmanagerSpec},
		"grafana":      grafana,
	}
	if !env.External() {
		// kind and Talos bind etcd, the scheduler, the controller-manager and
		// kube-proxy metrics to localhost, so these targets are always down
		// and only produce alerts.
		for _, k := range []string{"kubeEtcd", "kubeScheduler", "kubeControllerManager", "kubeProxy"} {
			values[k] = map[string]any{"enabled": false}
		}
	}
	return values, nil
}

// pvcTemplate is a Prometheus Operator storage spec for a volume of size on
// the default StorageClass.
func pvcTemplate(size string) map[string]any {
	return map[string]any{"volumeClaimTemplate": map[string]any{"spec": map[string]any{
		"accessModes": []any{"ReadWriteOnce"},
		"resources":   map[string]any{"requests": map[string]any{"storage": size}},
	}}}
}

// victoria-metrics-k8s-stack pins: chart 0.102.0 ships VictoriaMetrics
// v1.159.0 and its operator v0.76.0.
const (
	vmVersion      = "v1.159.0"
	vmChartVersion = "0.102.0"
	vmAppName      = "victoriametrics"
	vmNamespace    = "victoria-metrics"
	// vmRelease stays short: with the chart's own name as release, some object
	// names pass the 63 characters a Job or Service may have.
	vmRelease = "victoria-metrics"
	// vmName is what the custom resources are called; the operator prefixes
	// it with the component (vmsingle-vm, vmagent-vm, …).
	vmName          = "vm"
	vmGrafanaSecret = "victoria-metrics-grafana-admin" // #nosec G101 -- a Secret's name, not a credential
	vmAPIGroup      = "operator.victoriametrics.com"
	// vmNodeExporterPort is not the usual 9100: node-exporter uses the host
	// network, and kube-prometheus-stack's already has 9100 on every node.
	vmNodeExporterPort = 9101
)

// vmComponents are the custom resources the operator turns into workloads.
var vmComponents = strings.Join([]string{
	"vmsingles." + vmAPIGroup, "vmclusters." + vmAPIGroup, "vmagents." + vmAPIGroup,
	"vmalerts." + vmAPIGroup, "vmalertmanagers." + vmAPIGroup,
}, ",")

var victoriaMetricsApp = App{
	Name:        vmAppName,
	Aliases:     []string{"victoria-metrics"},
	Description: "VictoriaMetrics " + vmVersion + " (vmsingle, vmagent, vmalert, Alertmanager, Grafana)",
	Category:    CategoryObservability,
	Namespace:   vmNamespace,
	Detect:      []string{"deployment/" + vmRelease + "-victoria-metrics-operator"},
	Privileged:  true, // node-exporter uses the host network, PID namespace and hostPath
	CRD:         "vmsingles." + vmAPIGroup,
	Timeout:     15 * time.Minute,
	Expose: &Expose{
		DefaultHost: "victoriametrics." + cluster.LocalDomain,
		Service:     vmRelease + "-grafana",
		Port:        80,
		Protocol:    ProtocolHTTP,
		LocalPort:   3001,
	},
	preflight: requireStorageForProduction,
	prepare: func(ctx context.Context, env *Env) error {
		if err := env.ensurePasswordSecret(ctx, vmNamespace, vmGrafanaSecret, "admin"); err != nil {
			return err
		}
		return env.applyCABundle(ctx, vmNamespace)
	},
	chart: &helmChart{
		Release:   vmRelease,
		Chart:     "victoria-metrics-k8s-stack",
		Repo:      "https://victoriametrics.github.io/helm-charts/",
		Version:   vmChartVersion,
		Namespace: vmNamespace,
	},
	values:       vmValues,
	configure:    vmWaitOperational,
	check:        vmCheckScraping,
	beforeRemove: vmRemove,
	notes: func(ctx context.Context, env *Env, _ string) {
		printCredentials(ctx, env, vmNamespace, vmGrafanaSecret, "username", "password")
		fmt.Fprintf(env.Out, "   Query UI: http://localhost:8428/vmui  (after: kubectl --context %s port-forward -n %s svc/vmsingle-%s 8428:8428)\n", env.KubeContext, vmNamespace, vmName)
		fmt.Fprintf(env.Out, "   Status:   kubectl --context %s get vmsingle,vmagent,vmalert,vmalertmanager -n %s\n", env.KubeContext, vmNamespace)
	},
}

func vmValues(_ context.Context, env *Env, _ string) (map[string]any, error) {
	vmsingle := map[string]any{
		"retentionPeriod": "1d",
		// The chart asks for a 20Gi volume; null drops it, and the operator
		// then uses an emptyDir.
		"storage": nil,
	}
	alertmanager := map[string]any{}
	grafana := map[string]any{
		// The chart's own password changes on every render, so Argo CD would
		// keep replacing it.
		"admin": map[string]any{"existingSecret": vmGrafanaSecret, "userKey": "username", "passwordKey": "password"},
	}
	if env.production() {
		vmsingle["retentionPeriod"] = "15d"
		vmsingle["resources"] = map[string]any{
			"requests": map[string]any{"cpu": "200m", "memory": "1Gi"},
		}
		vmsingle["storage"] = map[string]any{
			"accessModes": []any{"ReadWriteOnce"},
			"resources":   map[string]any{"requests": map[string]any{"storage": "20Gi"}},
		}
		alertmanager["storage"] = pvcTemplate("2Gi")
		grafana["persistence"] = map[string]any{"enabled": true, "size": "5Gi"}
	}
	values := map[string]any{
		"fullnameOverride": vmName,
		"vmsingle":         map[string]any{"spec": vmsingle},
		"alertmanager":     map[string]any{"spec": alertmanager},
		"grafana":          grafana,
		"prometheus-node-exporter": map[string]any{
			"service": map[string]any{"port": vmNodeExporterPort, "targetPort": vmNodeExporterPort},
		},
		"victoria-metrics-operator": map[string]any{
			// Without cert-manager the chart makes a new webhook certificate
			// on every render, which Argo CD sees as a change each time. The
			// operator reports invalid objects in their status anyway.
			"admissionWebhooks": map[string]any{"enabled": false},
			// vmRemove does this for every install method.
			"crds": map[string]any{"cleanup": map[string]any{"enabled": false}},
		},
	}
	if env.CABundle != "" {
		// The sync job downloads the dashboards and rules from GitHub, and
		// the install fails when it does.
		volume, mount, sslCertDir := caBundleVolume()
		values["syncJob"] = map[string]any{
			"env":               []any{map[string]any{"name": "SSL_CERT_DIR", "value": sslCertDir}},
			"extraVolumes":      []any{volume},
			"extraVolumeMounts": []any{mount},
		}
	}
	if !env.External() {
		// kind and Talos bind these to localhost (see kpsValues); the chart
		// leaves kube-proxy off by itself.
		for _, k := range []string{"kubeEtcd", "kubeScheduler", "kubeControllerManager"} {
			values[k] = map[string]any{"enabled": false}
		}
	}
	return values, nil
}

// vmWaitOperational waits until the operator has rolled out every component:
// their workloads are not the chart's, so nothing before this is sure to have
// waited for them. It asks which exist, as --values may turn some off.
func vmWaitOperational(ctx context.Context, env *Env) error {
	out, err := env.kubectlQuiet(ctx, "get", vmComponents, "-n", vmNamespace, "-o", "name")
	if err != nil {
		return err
	}
	refs := strings.Fields(out)
	if len(refs) == 0 {
		return nil
	}
	args := append([]string{"wait", "--for=jsonpath={.status.updateStatus}=operational"}, refs...)
	return env.kubectl(ctx, append(args, "-n", vmNamespace, "--timeout="+remaining(ctx, 4*time.Minute).String())...)
}

// vmCheckScraping proves metrics flow from a target through vmagent into
// storage, by asking VictoriaMetrics (through the API server's proxy) how many
// targets are up.
func vmCheckScraping(ctx context.Context, env *Env) error {
	service := "vmsingle-" + vmName
	if !env.exists(ctx, vmNamespace, "service/"+service) {
		return nil // --values chose another storage, e.g. vmcluster
	}
	path := fmt.Sprintf("/api/v1/namespaces/%s/services/%s:8428/proxy/api/v1/query?query=%s",
		vmNamespace, service, url.QueryEscape("count(up==1)"))
	return retry(ctx, remaining(ctx, 3*time.Minute), 5*time.Second, func(ctx context.Context) error {
		out, err := env.kubectlQuiet(ctx, "get", "--raw", path)
		if err != nil {
			return fmt.Errorf("querying VictoriaMetrics: %w", err)
		}
		return vmHasResult([]byte(out))
	})
}

// vmHasResult reports an error unless a query response holds a result.
func vmHasResult(response []byte) error {
	var r struct {
		Status string `json:"status"`
		Data   struct {
			Result []json.RawMessage `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response, &r); err != nil {
		return fmt.Errorf("reading VictoriaMetrics' answer: %w", err)
	}
	if r.Status != "success" || len(r.Data.Result) == 0 {
		return errors.New("VictoriaMetrics has no metrics yet: vmagent has not scraped any target")
	}
	return nil
}

// vmRemove deletes the custom resources in the app's namespace while the
// operator is still running. Each carries a finalizer only the operator
// clears, so with the operator gone first --purge would hang on the namespace;
// clearing it is also what detaches the metrics volume from its VMSingle,
// which is why the volume survives an uninstall without --purge.
func vmRemove(ctx context.Context, env *Env) error {
	if err := env.pauseArgoSync(ctx, vmAppName); err != nil {
		return err
	}
	out, err := env.kubectlQuiet(ctx, "api-resources", "--api-group="+vmAPIGroup, "--namespaced", "-o", "name")
	if err != nil {
		return err
	}
	kinds := strings.Fields(out)
	if len(kinds) == 0 {
		return nil
	}
	_, err = env.kubectlQuiet(ctx, "delete", strings.Join(kinds, ","), "--all", "-n", vmNamespace,
		"--wait=true", "--timeout="+remaining(ctx, removeTimeout).String())
	return err
}
