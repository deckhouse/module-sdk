# Writing Deckhouse hooks with module-sdk

Use the SDK version selected by the hook's `go.mod`. Run `go list -m -f '{{.Dir}}' github.com/deckhouse/module-sdk`
from the hook module to locate its copy of this guide. Check local replacements in `go.mod` and `go.work`.

## Choose the hook type

Register the config and handler with `var _ = registry.RegisterFunc(config, handle)` and call
`app.Run()` once from `main`. Match the handler input to the config.

| Hook | Config | Handler input | Working example |
| --- | --- | --- | --- |
| Application | `*pkg.ApplicationHookConfig` | `*pkg.ApplicationHookInput` | [Application hook](examples/single-file-app-example/hooks/main.go) |
| Module | `*pkg.HookConfig` | `*pkg.HookInput` | [Module hook](examples/single-file-example/hooks/main.go) |

Module hooks can patch `ConfigValues`, use a Kubernetes client via `DC` and select namespaces.
Check the module's values key (for example, `myModule.internal.apiServers`) before writing a patch.
The rest of this guide covers applications.

## Application settings and computed values

Paths start at the application root. For a setting at `spec.settings.discovery.enabled`, read
`input.Settings.GetOk("discovery.enabled")`. Omit the package name and the `spec.settings` prefix.
Use `GetOk` when an explicit `false` or zero differs from an absent key.

| Data | Go hook | Helm template |
| --- | --- | --- |
| Instance identity | `input.Instance.Name()`, `input.Instance.Namespace()` from `APPLICATION_NAME`, `APPLICATION_NAMESPACE` | `.Application.Instance.Name`, `.Application.Instance.Namespace` |
| User settings with defaults | `input.Settings` (read-only, `CONFIG_VALUES_PATH`) | `.Application.Settings` |
| Merged application values | `input.Values` (patchable, `VALUES_PATH`) | `.Values` |
| Package name, images, registry and version | No dedicated input | `.Application.Package` |
| Platform globals | No dedicated input | `.Platform` on supported Deckhouse versions |

The [application executor](internal/executor/application.go) returns only the memory values patch
for application values. A hook cannot change the user's settings. The controller builds values in order:

1. Package `values.yaml`.
2. Defaults from `openapi/settings.yaml` and applicable runtime grant defaults.
3. User settings merged at the root.
4. Defaults from `openapi/values.yaml`.
5. Accumulated hook patches, reapplied when values are recalculated.

Declare computed fields in `openapi/values.yaml`. The controller applies new patches in strict mode
and validates the result. Check `Exists` before removing a path. Keep outputs deterministic, especially
in `OnAfterHelm`, where changing the values checksum can trigger another Helm upgrade.

## Read Kubernetes objects

Declare a `pkg.ApplicationKubernetesConfig` for each snapshot. Bindings are scoped to the instance
namespace. There is no `NamespaceSelector` or `input.DC.GetK8sClient` for applications.
Snapshots are unavailable during `OnStartup`. For data needed before rendering, use `OnBeforeHelm`
and keep `WaitForSynchronization` enabled. Use `input.PatchCollector` for writes in the instance
namespace. The controller applies the object name prefix.

For example, bind Pods with `Name: "pods"` and `JqFilter: ".metadata.name"`. Decode the filter
result as a string per Pod. With a boolean setting and a declared string array, a handler can do this:

```go
func handle(_ context.Context, input *pkg.ApplicationHookInput) error {
    names := []string{}
    if enabled, ok := input.Settings.GetOk("discovery.enabled"); ok && enabled.Bool() {
        pods, err := objectpatch.UnmarshalToStruct[string](input.Snapshots, "pods")
        if err != nil {
            return err
        }
        names = pods
        sort.Strings(names)
    }
    input.Values.Set("internal.podNames", names)
    return nil
}
```

Import `objectpatch` from `github.com/deckhouse/module-sdk/pkg/object-patch`. Writing an empty
array clears earlier results when discovery is disabled or the last Pod disappears.

## Helm and .Platform

Deckhouse [v1.76.15](https://github.com/deckhouse/deckhouse/blob/v1.76.15/deckhouse-controller/internal/packages/apps/app.go)
supplies the `.Application` root. [v1.77.1](https://github.com/deckhouse/deckhouse/blob/v1.77.1/deckhouse-controller/internal/packages/apps/app.go)
also supplies `.Platform`. Check the package's minimum Deckhouse version before relying on it.
The controller passes settings and values to Go hooks separately from these Helm roots.
Keep logic that needs `.Application.Package.Images` or `.Platform` in templates, or expose an explicit setting.

Read `global.<path>` as `.Platform.<path>`. For example, use `.Platform.applications.ingressClass`,
`.Platform.applications.publicDomainTemplate` and `.Platform.applications.https.mode` for application
defaults, and `.Platform.discovery.clusterDomain` for the cluster domain. Avoid `.Platform.internal`.
Neither `.Values.platform` nor `.Values.global` is an automatic alias.

Check the target Deckhouse release against the [global settings](https://github.com/deckhouse/deckhouse/blob/v1.77.1/global-hooks/openapi/config-values.yaml),
[computed globals](https://github.com/deckhouse/deckhouse/blob/v1.77.1/global-hooks/openapi/values.yaml)
and [values storage](https://github.com/deckhouse/deckhouse/blob/v1.77.1/deckhouse-controller/internal/packages/values/storage.go).
These belong to the controller and can change independently of the SDK.

## Verify changes

Run `go test ./...` from the hook's own Go module. The SDK examples have separate modules.
Follow the [application tests](examples/single-file-app-example/hooks/main_test.go) to supply
settings and snapshots independently and assert patch paths and JSON values. Cover missing settings,
empty snapshots and decoding errors. See [TESTING.md](TESTING.md) for test helpers and the functional harness.

## Selected SDK declarations

In the SDK repository, run `make generate-agents` after API changes. Review the guidance above
when changing hook semantics. The declarations below come from [pkg](pkg) and omit method bodies.

<!-- Generated by make generate-agents. Keep this section last. -->

```go
type HookInput struct {
	Snapshots Snapshots

	Values           PatchableValuesCollector
	ConfigValues     PatchableValuesCollector
	PatchCollector   PatchCollector
	MetricsCollector MetricsCollector

	DC DependencyContainer

	Logger Logger
}

type ApplicationHookInput struct {
	Snapshots Snapshots

	Instance Instance

	Values           PatchableValuesCollector
	Settings         ReadableValuesCollector
	PatchCollector   NamespacedPatchCollector
	MetricsCollector MetricsCollector

	DC ApplicationDependencyContainer

	Logger Logger
}

type Instance interface {
	// Name returns application instance name
	Name() string
	// Namespace returns application instance namespace
	Namespace() string
}

type ApplicationHookConfig struct {
	Metadata HookMetadata
	Schedule []ScheduleConfig

	Kubernetes []ApplicationKubernetesConfig

	// OnStartup runs before snapshots are available. Application hooks have no
	// Kubernetes client. Use a Kubernetes binding to read objects after synchronization.
	OnStartup          *OrderedConfig
	OnBeforeHelm       *OrderedConfig
	OnAfterHelm        *OrderedConfig
	OnBeforeDeleteHelm *OrderedConfig
	OnAfterDeleteHelm  *OrderedConfig

	// AllowFailure applies to every Kubernetes and Schedule binding that does not set
	// its own AllowFailure. OnStartup and Before/After Helm bindings cannot be allowed to fail.
	AllowFailure bool
	Queue        string

	Settings *HookConfigSettings
}

type ApplicationKubernetesConfig struct {
	// Name is a key in snapshots map.
	Name string
	// APIVersion of objects. "v1" is used if not set.
	APIVersion string
	// Kind of objects.
	Kind string
	// NameSelector used to subscribe on object by its name.
	NameSelector *NameSelector
	// LabelSelector used to subscribe on objects by matching their labels.
	LabelSelector *metav1.LabelSelector
	// FieldSelector used to subscribe on objects by matching specific fields (the list of fields is narrow, see shell-operator documentation).
	FieldSelector *FieldSelector
	// ExecuteHookOnEvents is true by default. Set to false if only snapshot update is needed.
	ExecuteHookOnEvents *bool
	// ExecuteHookOnSynchronization is true by default. Set to false if only snapshot update is needed.
	ExecuteHookOnSynchronization *bool
	// WaitForSynchronization is true by default. Set to false if beforeHelm is not required this snapshot on start.
	WaitForSynchronization *bool
	// JqFilter filters results from kubernetes objects.
	JqFilter string
	// AllowFailure allows the hook to fail without stopping execution.
	AllowFailure *bool

	ResynchronizationPeriod string
}

type ApplicationDependencyContainer interface {
	GetHTTPClient(options ...HTTPOption) HTTPClient

	GetRegistryClient(repo string, options ...RegistryOption) (RegistryClient, error)
	MustGetRegistryClient(repo string, options ...RegistryOption) RegistryClient

	GetClock() clockwork.Clock
}

type ReadableValuesCollector interface {
	ArrayCount(path string) (int, error)
	Exists(path string) bool
	Get(path string) gjson.Result
	GetOk(path string) (gjson.Result, bool)
	GetPatches() []*utils.ValuesPatchOperation
	GetRaw(path string) any
}

type PatchableValuesCollector interface {
	ArrayCount(path string) (int, error)
	Exists(path string) bool
	Get(path string) gjson.Result
	GetOk(path string) (gjson.Result, bool)
	GetPatches() []*utils.ValuesPatchOperation
	GetRaw(path string) any
	Remove(path string)
	Set(path string, value any)
}

type Snapshots interface {
	Get(key string) []Snapshot
}

type NamespacedPatchCollector interface {
	// Create creates the object in the cluster.
	Create(object runtime.Object)
	// CreateIfNotExists creates the object only if it does not already exist.
	CreateIfNotExists(object runtime.Object)
	// CreateOrUpdate creates the object if it does not exist, or updates it if it does.
	CreateOrUpdate(object runtime.Object)

	// Delete removes the object using foreground cascading deletion.
	// The API server adds the "foregroundDeletion" finalizer and sets deletionTimestamp.
	// The object remains until the garbage collector deletes all dependents
	// with ownerReference.blockOwnerDeletion=true.
	Delete(apiVersion, kind, name string)
	// DeleteInBackground removes the object immediately while the garbage collector
	// deletes dependents in the background.
	DeleteInBackground(apiVersion, kind, name string)
	// DeleteNonCascading removes the object without deleting its dependents (orphans them).
	DeleteNonCascading(apiVersion, kind, name string)

	// PatchWithJSON applies a RFC6902 JSON Patch to the object.
	// This format requires explicit operations (add, remove, replace, etc.) with paths and values.
	// See https://tools.ietf.org/html/rfc6902 for details.
	PatchWithJSON(jsonPatch any, apiVersion, kind, name string, opts ...PatchCollectorOption)
	// PatchWithMerge applies a RFC7396 JSON Merge Patch to the object.
	// This format merges the patch directly into the object, replacing values at matching paths.
	// See https://tools.ietf.org/html/rfc7396 for details.
	PatchWithMerge(mergePatch any, apiVersion, kind, name string, opts ...PatchCollectorOption)
	// PatchWithJQ mutates the object using a jq filter expression.
	PatchWithJQ(jqfilter, apiVersion, kind, name string, opts ...PatchCollectorOption)

	// Operations returns all collected patch operations.
	Operations() []PatchCollectorOperation
}

```
