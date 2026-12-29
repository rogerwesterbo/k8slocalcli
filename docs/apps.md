# Apps

k8slocalcli can install a catalog of apps into a cluster — one it created, or
any cluster in your kubeconfig. This page covers what each app gives you and
how installing, sizing and removing them works. How it works inside is in
[how-it-works.md](how-it-works.md#app-lifecycle).

- [Choosing apps](#choosing-apps)
- [Install methods](#install-methods)
- [Profiles: dev or production](#profiles-dev-or-production)
- [The catalog](#the-catalog)
- [Presets](#presets)
- [Your own chart values](#your-own-chart-values)
- [Other clusters](#other-clusters)
- [What is checked](#what-is-checked)
- [Uninstalling](#uninstalling)
- [kind and Talos differences](#kind-and-talos-differences)

## Choosing apps

```sh
k8slocalcli app install                       # form: cluster, profile, preset, apps
k8slocalcli app install keycloak valkey --cluster dev
k8slocalcli create --name dev --preset observability --app nyancat
```

An app is written `name[:method][=hostname]`, e.g. `argocd`,
`argocd:manifest`, `argocd=cd.localtest.me`. `k8slocalcli app list` shows every
app with its methods and default hostname.

Dependencies are added for you: `keycloak` brings `cnpg`, `<app>:flux` brings
`flux`, `<app>:argo` brings `argocd`. A dependency that is already installed is
left alone.

## Install methods

| Method | What happens |
|--------|--------------|
| `helm` | `helm upgrade --install` (default for apps with a chart) |
| `manifest` | the upstream install YAML is applied with `kubectl` |
| `flux` | a Flux `HelmRelease` (plus its source) — Flux installs and keeps it in sync |
| `argo` | an Argo CD `Application` — Argo CD installs and keeps it in sync |

`flux` and `argo` use the same chart and values as `helm`, so switching method
does not change what you get. In the forms, the **Install method** field sets
one method for every selected app that supports it (the status line names the
ones that keep their own); a single app's method is changed with ←/→ on its row
in the Apps checklist. Flux and Argo CD themselves are installed with
`helm` or `manifest`.

## Profiles: dev or production

| | `dev` (default) | `production` |
|--|--|--|
| Meant for | throwaway testing | testing upgrades, failover and persistence on something shaped like a real setup |
| Replicas | one | two or three where the app supports it |
| Data | ephemeral where the app allows it | persistent volumes on the default StorageClass |
| Modes | dev modes (OpenBao dev server, Keycloak `start-dev`) | real server modes |
| Needs | nothing | a default StorageClass (install `local-path` on Talos) |

`app install` asks when `--profile` is not given; `create --profile` and the
create form set it for the apps installed with the cluster. Nothing here is
meant to carry real production traffic.

## The catalog

Hostnames are under `localtest.me`, which resolves to `127.0.0.1`; on a second
cluster add its port, e.g. `:8080`. Logins are printed after installing and by
`k8slocalcli info <cluster>` at any time.

### Networking

**metallb** — MetalLB, `LoadBalancer` Services (L2). On a k8slocalcli cluster it
gets an address pool from the top of the cluster's Docker network (e.g.
`172.18.255.200-250`). On macOS/Windows those addresses are not reachable from
your machine — use the gateway or `port-forward`. On other clusters no pool is
created; add an `IPAddressPool` yourself.

### Storage

**local-path** — node-local volumes, StorageClass `local-path` (made the
default when there is none). kind already ships it, so on kind it is reported
as installed and left alone. On Talos volumes go to
`/var/lib/kubelet/local-path-provisioner` (the only part of `/var` Talos' kubelet
shares with the node, which volumes mounted with a `subPath` need).

**nfs** — an NFS server inside the cluster plus its provisioner: StorageClass
`nfs` with **ReadWriteMany** volumes, no NFS server needed elsewhere. dev keeps
the exported data on the server pod's node; production on a 20Gi volume.

**longhorn** — replicated block storage, StorageClass `longhorn`, UI at
`longhorn.localtest.me`. Needs `open-iscsi` on every node, which kind and
Talos nodes running in Docker do not have — you are asked before trying. Meant
for real clusters (`--context`). Replicas: 1 (dev) / 3 (production).

**trident** — NetApp Trident, the CSI driver (`csi.trident.netapp.io`) for
ONTAP, Azure NetApp Files, Google Cloud NetApp Volumes and other NetApp storage,
installed through its operator. It provisions nothing on its own: add a
`TridentBackendConfig` (plus a credentials Secret) in namespace `trident` for a
storage system the nodes can reach, then a StorageClass with that provisioner
([backends](https://docs.netapp.com/us-en/trident/trident-use/backends.html)).
Useful locally to try the operator and your manifests; real volumes need a
NetApp system on the network. Autosupport is off. Same in dev and production.

### GitOps

**flux** — Flux, for `<app>:flux` and your own `GitRepository`/`Kustomization`s.

**argocd** — Argo CD, UI at `argocd.localtest.me`, login `admin` with the
password shown by `info`. CLI: `argocd login argocd.localtest.me --grpc-web
--plaintext`.

Behind a TLS-intercepting proxy both are given the CA files in
`~/.k8slocalcli/ca-certificates`, so they can pull charts.

### Platform

**crossplane** — Crossplane; add providers from the Upbound marketplace.

### Virtualization

**kubevirt** — KubeVirt, virtual machines as Kubernetes resources
(`VirtualMachine`, `VirtualMachineInstance`). The install boots a small
CirrOS VM to prove it works. Use it with `virtctl` (`kubectl krew install
virt`); the notes after installing show a test VM.

- **Apple Silicon: not available.** Docker Desktop has no `/dev/kvm`, and
  without KVM KubeVirt cannot run VMs on arm64 at all (it allows only the
  `host-passthrough` CPU there, which QEMU cannot emulate). This holds for kind
  and Talos alike. The forms show kubevirt as `unsupported` and say why;
  `create --app kubevirt` stops before building the cluster, and `app install`
  before installing anything. arm64 nodes **with** KVM (a Linux arm server via
  `--context`) are fine.
- **amd64 Docker hosts:** k8slocalcli clusters allow QEMU emulation, so VMs run
  (slowly); a node that has KVM (kind on a Linux host) still uses it. On kind
  under Docker Desktop the pod network's MTU is 65535, more than a VM's network
  device accepts, so VMs with the default pod network may not start — the
  install then fails with KubeVirt's own message. Talos uses MTU 1500.
- `--context` clusters keep KubeVirt's defaults (KVM required).

**cdi** — the Containerized Data Importer: a `DataVolume` imports a disk image
(an http(s) URL, a containerdisk from a registry, or an upload) into a PVC for
a VM to boot from. Needs a default StorageClass. The install imports a small
containerdisk to prove it works. Independent of kubevirt, but meant for it.
Behind a TLS-intercepting proxy, http(s) imports need the proxy's CA in a
ConfigMap named by the DataVolume's `certConfigMap`; registry imports with
`pullMethod: node` use the nodes' trust instead.

Neither has a Helm chart upstream, so both install via `manifest` only, and the
profiles change nothing.

### Data

**cnpg** — the CloudNativePG operator **and** a Postgres cluster `postgres` in
namespace `postgres` (database `app`; login in Secret `postgres/postgres-app`).
1 instance / 1Gi (dev), 3 instances / 10Gi (production).

**valkey** — Valkey (the official chart, not Bitnami's) at
`valkey.valkey.svc:6379`. dev: one instance, no password. production: a
primary with two replicas on volumes and a password in Secret
`valkey/valkey-users`.

### Security

**cert-manager** — cert-manager. Also installed automatically with
`--tls verified`, via `--cert-manager-method` (helm by default). Asking for it
as an app then changes nothing: the create form shows it as *included*, and
`--app cert-manager` is skipped. `--app cert-manager:<another method>` is
refused before the cluster is built, since one app has one install method.

**openbao** — OpenBao, UI at `openbao.localtest.me`. dev: the in-memory dev
server, unsealed, token `root`, data lost on restart. production: a real
server with storage that starts **sealed and uninitialised** — run the `bao
operator init` / `unseal` commands that are printed.

**keycloak** — Keycloak at `keycloak.localtest.me` on its own CloudNativePG
database (brings `cnpg`). The admin password is generated (shown by `info`); it
is a bootstrap admin, so create a permanent one. dev: `start-dev`, 1 replica.
production: `start` behind the gateway, 2 replicas.

**trivy-operator** — vulnerability and configuration reports
(`kubectl get vulnerabilityreports -A`, after a few minutes). dev limits scans
to fixable vulnerabilities and two at a time.

**neuvector** — NeuVector container runtime security (network and process
monitoring, vulnerability and compliance scans), UI at
`neuvector.localtest.me`. Log in as `admin` with the generated bootstrap
password (shown by `info`); the first login asks you to set a new one. The
manager serves plain HTTP behind the gateway. dev: one controller and one
scanner. production: the chart's three of each. It needs about 2 GiB on one
node (manager ~0.9 GiB, controller ~0.55 GiB), more than a default 2 GiB Talos
node has left: create Talos clusters with `--node-memory 4`. Uninstall also
removes the webhook configurations the controller registers at runtime.

### Observability

**metrics-server** — `kubectl top` and HPA metrics.

**kube-prometheus-stack** (also `prometheus`) — Prometheus, Alertmanager and
Grafana at `grafana.localtest.me` (login shown by `info`). Picks up
ServiceMonitors from every namespace. dev: 1 day retention, no volumes.
production: 15 days on a 20Gi volume, Alertmanager and Grafana on volumes, so
it needs a default StorageClass (install `local-path` first on Talos; kind has
one). The Prometheus Operator's CRDs are installed by k8slocalcli itself and
ready before the operator starts; they stay when the app is uninstalled.

**victoriametrics** (also `victoria-metrics`) — VictoriaMetrics' Kubernetes
stack: the operator, `vmsingle` (storage), `vmagent` (scraping), `vmalert`,
Alertmanager, and Grafana with ready-made dashboards at
`victoriametrics.localtest.me` (login shown by `info`). The notes show the
`port-forward` for vmui, VictoriaMetrics' own query page. It picks up
`VMServiceScrape`s and `VMRule`s from every namespace, and Prometheus'
`ServiceMonitor`s and `PrometheusRule`s when those CRDs exist. dev: 1 day
retention, no volumes. production: 15 days on a 20Gi volume, Alertmanager and
Grafana on volumes, so it needs a default StorageClass. The install checks that
metrics really arrive. The dashboards and alert rules are downloaded from
GitHub during the install, so the cluster needs internet access. It can run
next to kube-prometheus-stack (its node-exporter uses port 9101), but either
one is enough. VictoriaLogs and VictoriaTraces are off; turn them on with
[your own values](#your-own-chart-values) (`vlsingle.enabled`,
`vtsingle.enabled`).

### Management

**k8sdockside** — a Kubernetes dashboard at `k8sdockside.localtest.me`, newest
release. Admin login generated (shown by `info`). Every signed-in user acts with
the dashboard's own permissions: `cluster-admin` on dev, read-only on
production — change it with [your own values](#your-own-chart-values). Its data
is on a volume whenever the cluster has a default StorageClass. It always runs
**one replica**, on production too: open terminals, log streams and watches
live in the server's memory, so the chart fixes the Deployment at one replica
(with the `Recreate` strategy) and has no setting to change that.

### Demo

**nyancat** — a small demo web app at `nyancat.localtest.me`, newest release.

## Presets

| Preset | Apps |
|--------|------|
| `observability` | metrics-server, kube-prometheus-stack |
| `platform` | cert-manager, openbao, cnpg, keycloak, trivy-operator |
| `gitops` | flux, argocd, nyancat, k8sdockside |
| `data` | cnpg, valkey, nfs |
| `storage` | local-path, nfs |
| `demo` | nyancat, k8sdockside |

`--preset` can be repeated and combined with named apps. In the forms, ←/→
browses presets without changing your selection; Enter uses the one shown, and
`none` clears it.

## Your own chart values

`--values <app>=<file.yaml>` (repeatable) is merged over k8slocalcli's own
values the way Helm merges values files, for the `helm`, `flux` and `argo`
methods. For example, k8sdockside with edit rights instead of cluster-admin:

```yaml
# rbac.yaml → k8slocalcli app install k8sdockside --values k8sdockside=rbac.yaml --reinstall
rbac:
  mode: none                 # readonly | admin | custom (with rbac.rules) | none
  extraClusterRoles: [edit]
```

## Other clusters

`--context <kube-context>` installs into, or uninstalls from, any cluster in
your kubeconfig. Such a cluster gets no gateway routes (use `kubectl
port-forward`), no MetalLB pool, and metrics-server keeps its secure defaults.
You are asked which profile to use.

## What is checked

Every app goes through the same steps, each with its own time limit, and a
failure says which step it was:

1. the cluster answers;
2. tools, dependencies and requirements are in place, and whether it is
   already installed — you are asked before it is re-applied (`--reinstall`
   skips the question);
3. install (10 minutes; 15 for Longhorn, Keycloak, kube-prometheus-stack,
   VictoriaMetrics, KubeVirt and CDI);
4. every workload finished rolling out (5 minutes);
5. it actually works (5 minutes) — e.g. a volume is written, `valkey-cli ping`
   answers, the metrics API responds, the cert-manager webhook accepts requests,
   a VM boots.

## Uninstalling

```sh
k8slocalcli app uninstall                     # form: pick the installed apps
k8slocalcli app uninstall keycloak cnpg --cluster dev --purge
```

An app is removed the way it was installed: its Application or HelmRelease is
deleted (Argo CD or Flux removes what they deployed), its Helm release is
uninstalled, or its manifest is deleted.

- **Kept** unless you pass `--purge`: the app's namespace, with its generated
  passwords and data volumes. CRDs are kept — deleting one would delete
  every resource of that kind in the cluster (KubeVirt and CDI excepted, below).
- **Refused** while something still needs the app — keycloak needs cnpg, apps
  installed with `:flux`/`:argo` need Flux/Argo CD, verified HTTPS needs
  cert-manager. `--force` removes it anyway.
- **KubeVirt and CDI** delete all their CRDs when removed, and with them every
  `VirtualMachine` or `DataVolume` in the cluster, so uninstalling is refused
  while any exist. Even with `--force`, KubeVirt refuses while a VM is running
  and CDI while a DataVolume exists.
- **trident** is refused while `TridentBackendConfig`s or volumes it
  provisioned exist (they could no longer be attached or deleted). Its
  `TridentNode`/`TridentVersion` objects stay in namespace `trident` for a
  re-install until you `--purge`.
- **Never touched**: installs k8slocalcli did not make, such as kind's own
  local-path-provisioner. They are listed in the form but cannot be selected.

## kind and Talos differences

- Talos enforces Pod Security `baseline`; apps that need host access (local-path,
  NFS, Longhorn, Trident, MetalLB, kube-prometheus-stack, VictoriaMetrics, Trivy, NeuVector, KubeVirt) get their namespace
  labelled `privileged` automatically. If one was installed without the labels
  (by an older k8slocalcli), the next `app install` adds them — otherwise, for
  example, a new app's volume stays Pending because local-path's helper pod is
  rejected.
- `k8slocalcli app doctor --cluster <name>` finds pods Pod Security rejects in
  **any** namespace, your own workloads included, and `--fix` allows them
  (catalog apps directly; other namespaces only after you confirm, since that
  turns their restrictions off).
- Talos has no default StorageClass: install `local-path` first for cnpg,
  Keycloak, CDI and the production profile.
- kind ships local-path already; it is detected and left alone.
