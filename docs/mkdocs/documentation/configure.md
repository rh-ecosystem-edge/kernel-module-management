# Configuring

To override KMM defaults, create or edit the `kmm-operator-manager-config` ConfigMap in the operator namespace.
Changes to `allowedNamespaces` take effect on the next `Module` or `BootModuleConfig` request without a pod restart.
For other settings, restart the controller after updating the ConfigMap.

```shell
kubectl rollout restart -n "$namespace" deployment/kmm-operator-controller
```

The value of `$namespace` depends on your [installation method](install.md).

## Example
```yaml
apiVersion: v1
data:
  controller_config.yaml: |
    worker:
      firmwareHostPath: /example/different/firmware/path
kind: ConfigMap
metadata:
  name: kmm-operator-manager-config
  namespace: openshift-kmm
```

### Note
If you want to configure `KMM Hub`, then create the `ConfigMap` with the name `kmm-operator-hub-manager-config` instead
in the KMM-hub controller's namespace.

## Permission to manage modules

KMM checks for both the `ValidatingAdmissionPolicy` and `ValidatingAdmissionPolicyBinding`
APIs in `admissionregistration.k8s.io/v1`. OpenShift supports these APIs from version 4.17.
When either API is missing, KMM logs a warning, emits a `ValidatingAdmissionPolicyUnavailable`
Warning event and skips the additional permission checks below. KMM checks again every
minute and installs the policy once both APIs are available.

Before upgrading, check which users and automation create, patch or update KMM resources.
In addition to the usual Kubernetes permissions, each writer needs a specific verb on the target
`Namespace` object. This includes automation that deploys a `Module` on a managed cluster.

| Resource | Required verb on the namespace |
| --- | --- |
| `Module` | `manage-kmm-modules` |
| `BootModuleConfig` | `manage-kmm-bootmoduleconfigs` |

KMM grants both verbs to its controller so that it can update finalizers.
The check does not apply to reads, deletes or status updates.

For example, a cluster administrator can allow the `driver-maintainers` group to manage
`Module` resources in the `drivers` namespace. Use a `ClusterRoleBinding` because
`Namespace` is cluster-scoped. Keep `resourceNames` to limit this grant to `drivers`.

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: manage-modules-in-drivers
rules:
  - apiGroups: [""]
    resources: ["namespaces"]
    resourceNames: ["drivers"]
    verbs: ["manage-kmm-modules"]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: manage-modules-in-drivers
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: manage-modules-in-drivers
subjects:
  - kind: Group
    apiGroup: rbac.authorization.k8s.io
    name: driver-maintainers
```

When both APIs are available, KMM creates or adopts the `kmm-resource-access` policy and binding from
[Red Hat solution 7151436](https://access.redhat.com/solutions/7151436) and enforces `Deny` and `Audit`.
If you applied the workaround, keep your access grants and stop managing the policy and binding
in GitOps. KMM restores its settings if these objects are changed or deleted.

## Reference

#### `allowedNamespaces`

Use this optional list to restrict where users can create or update a `Module` or `BootModuleConfig`.
For example, to allow only the `drivers` and `hardware-team` namespaces, add this setting under
`controller_config.yaml`.

```yaml
allowedNamespaces:
  - drivers
  - hardware-team
```

Use exact namespace names. Choose namespaces where you trust anyone with write access to these resources
to manage drivers on nodes. The list does not grant any Kubernetes permissions. Restrict who can change
or delete the operator ConfigMap, since anyone with that access can remove the restriction.

Both webhooks read the ConfigMap in the operator namespace on each create or update. If the ConfigMap
or field is absent, or the list is empty, all namespaces are allowed. If a webhook cannot read or parse
the configuration, it rejects the request until the problem is fixed.

Excluding a namespace blocks all creates and updates for both resources there, including updates that
remove finalizers. Finish any deletions before excluding the namespace. If a resource is stuck in
`Terminating`, add its namespace back until deletion finishes.

On managed clusters, include the namespace where the hub creates Modules on the spoke.

#### `healthProbeBindAddress`

Defines the address on which the operator should listen for kubelet health probes.  
Default value: `:8081`.

#### `job.gcDelay`

Defines the duration for which successful build pods should be preserved before they are deleted.  
Refer to the Go [`ParseDuration`](https://pkg.go.dev/time#ParseDuration) function documentation to understand valid
values for this setting.  
Default value: `0s`.

#### `leaderElection.enabled`

Determines whether [leader election](https://kubernetes.io/docs/concepts/architecture/leases/) is used to ensure that
only one replica of the KMM operator is running at any time.  
Default value: `true`.

#### `leaderElection.resourceID`

Determines the name of the resource that leader election will use for holding the leader lock.  
Default value: `kmm.sigs.x-k8s.io` for KMM and `kmm-hub.sigs.x-k8s.io` for KMM-hub.

#### `metrics.bindAddress`

Determines the bind address for the metrics server.
Set this to "0" to disable the metrics server.  
Default value: `0.0.0.0:8443`.

#### `metrics.disableHTTP2`

If `true`, disables HTTP/2 for the metrics server, as a mitigation for
[CVE-2023-44487](https://access.redhat.com/security/cve/cve-2023-44487).  
Default value: `true`.

#### `metrics.enableAuthnAuthz`

Determines if metrics should be authenticated (via `TokenReviews`) and authorized (via `SubjectAccessReviews`) with the
kube-apiserver.  
For the authentication and authorization the controller needs a ClusterRole with the following rules:

  - `apiGroups: authentication.k8s.io, resources: tokenreviews, verbs: create`
  - `apiGroups: authorization.k8s.io, resources: subjectaccessreviews, verbs: create`

To scrape metrics e.g. via Prometheus the client needs a `ClusterRole` with the following rule:

  - `nonResourceURLs: "/metrics", verbs: get`

Default value: `true`.

#### `metrics.secureServing`

Determines whether the metrics should be served over HTTPS instead of HTTP.  
Default value: `true`.

#### `webhook.disableHTTP2`

If `true`, disables HTTP/2 for the webhook server, as a mitigation for
[CVE-2023-44487](https://access.redhat.com/security/cve/cve-2023-44487).  
Default value: `true`.

#### `webhook.port`

Defines the port on which the operator should be listening for webhook requests.  
Default value: `9443`.

#### `worker.runAsUser`

Determines the value of the `runAsUser` field of the worker container's
[SecurityContext](https://kubernetes.io/docs/tasks/configure-pod-container/security-context/).  
Default value: `0`.

#### `worker.seLinuxType`

Determines the value of the `seLinuxOptions.type` field of the worker container's
[SecurityContext](https://kubernetes.io/docs/tasks/configure-pod-container/security-context/).  
Default value: `spc_t`.

#### `worker.firmwareHostPath`

If set, the value of this field will be written by the worker into the `/sys/module/firmware_class/parameters/path` file
on the node.
This sets the [kernel's firmware search path](firmwares.md#setting-the-kernels-firmware-search-path).  
Default value: `/var/lib/firmware`.
