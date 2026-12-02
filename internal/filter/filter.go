package filter

import (
	"context"
	"github.com/go-logr/logr"
	buildv1 "github.com/openshift/api/build/v1"
	imagev1 "github.com/openshift/api/image/v1"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/kubectl/pkg/util/podutils"
	clusterv1 "open-cluster-management.io/api/cluster/v1"
	"reflect"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sort"
	"strings"

	hubv1beta1 "github.com/rh-ecosystem-edge/kernel-module-management/api-hub/v1beta1"
	kmmv1beta1 "github.com/rh-ecosystem-edge/kernel-module-management/api/v1beta1"
	"github.com/rh-ecosystem-edge/kernel-module-management/internal/constants"
	"github.com/rh-ecosystem-edge/kernel-module-management/internal/mcfg"
	"github.com/rh-ecosystem-edge/kernel-module-management/internal/nmc"
	"github.com/rh-ecosystem-edge/kernel-module-management/internal/utils"
)

func HasLabel(label string) predicate.Predicate {
	return predicate.NewPredicateFuncs(func(o client.Object) bool {
		return o.GetLabels()[label] != ""
	})
}

func DeviceClassToModuleReconcileRequest(_ context.Context, obj client.Object) []reconcile.Request {
	labels := obj.GetLabels()
	modName := labels[constants.ModuleNameLabel]
	modNs := labels[constants.ModuleNamespaceLabel]
	if modName == "" || modNs == "" {
		return nil
	}
	return []reconcile.Request{
		{NamespacedName: types.NamespacedName{Name: modName, Namespace: modNs}},
	}
}

var skipDeletions predicate.Predicate = predicate.Funcs{
	DeleteFunc: func(_ event.DeleteEvent) bool { return false },
}

var skipCreations predicate.Predicate = predicate.Funcs{
	CreateFunc: func(_ event.CreateEvent) bool { return false },
}

var nodeTaintsChanged predicate.Predicate = predicate.Funcs{
	UpdateFunc: func(e event.UpdateEvent) bool {
		oldNode, ok := e.ObjectOld.(*v1.Node)
		if !ok {
			return false
		}

		newNode, ok := e.ObjectNew.(*v1.Node)
		if !ok {
			return false
		}

		if !reflect.DeepEqual(newNode.Spec.Taints, oldNode.Spec.Taints) {
			return true
		}

		return false
	},
}

var kmmClusterClaimChanged predicate.Predicate = predicate.Funcs{
	UpdateFunc: func(e event.UpdateEvent) bool {
		oldManagedCluster, ok := e.ObjectOld.(*clusterv1.ManagedCluster)
		if !ok {
			return false
		}

		newManagedCluster, ok := e.ObjectNew.(*clusterv1.ManagedCluster)
		if !ok {
			return false
		}

		newClusterClaim := clusterClaim(constants.KernelVersionsClusterClaimName, newManagedCluster.Status.ClusterClaims)
		if newClusterClaim == nil {
			return false
		}
		oldClusterClaim := clusterClaim(constants.KernelVersionsClusterClaimName, oldManagedCluster.Status.ClusterClaims)

		return !reflect.DeepEqual(newClusterClaim, oldClusterClaim)
	},
}

var moduleBuildSuccess predicate.Predicate = predicate.Funcs{
	UpdateFunc: func(e event.UpdateEvent) bool {
		build, ok := e.ObjectNew.(*buildv1.Build)
		if !ok {
			return true
		}
		if build.Status.Phase == buildv1.BuildPhaseComplete {
			return true
		}

		return false
	},
}

func clusterClaim(name string, clusterClaims []clusterv1.ManagedClusterClaim) *clusterv1.ManagedClusterClaim {
	for _, clusterClaim := range clusterClaims {
		if clusterClaim.Name == name {
			return &clusterClaim
		}
	}
	return nil
}

type Filter struct {
	client    client.Client
	nmcHelper nmc.Helper
}

func New(client client.Client, nmcHelper nmc.Helper) *Filter {
	return &Filter{
		client:    client,
		nmcHelper: nmcHelper,
	}
}

func ListModulesForNMC(_ context.Context, obj client.Object) []reconcile.Request {
	modules := sets.New[reconcile.Request]()

	for k := range obj.GetLabels() {
		if ok, ns, name := nmc.IsModuleConfiguredLabel(k); ok {
			modules.Insert(reconcile.Request{
				NamespacedName: types.NamespacedName{Namespace: ns, Name: name},
			})

			continue
		}

		if ok, ns, name := nmc.IsModuleInUseLabel(k); ok {
			modules.Insert(reconcile.Request{
				NamespacedName: types.NamespacedName{Namespace: ns, Name: name},
			})
		}
	}

	return modules.UnsortedList()
}

func filterRelevantNodeUpdates() predicate.Predicate {
	return predicate.Funcs{
		UpdateFunc: func(e event.UpdateEvent) bool {
			oldNode, okOld := e.ObjectOld.(*v1.Node)
			newNode, okNew := e.ObjectNew.(*v1.Node)
			if !okOld || !okNew {
				return false
			}

			if !reflect.DeepEqual(oldNode.Spec, newNode.Spec) {
				return true
			}

			if !reflect.DeepEqual(oldNode.Labels, newNode.Labels) {
				return true
			}

			if !reflect.DeepEqual(oldNode.Status.NodeInfo, newNode.Status.NodeInfo) {
				return true
			}

			oldReadyCondition := getNodeReadyConditionStatus(oldNode)
			newReadyCondition := getNodeReadyConditionStatus(newNode)

			return oldReadyCondition != newReadyCondition
		},
	}
}

func getNodeReadyConditionStatus(node *v1.Node) v1.ConditionStatus {
	for _, cond := range node.Status.Conditions {
		if cond.Type == v1.NodeReady {
			return cond.Status
		}
	}
	return v1.ConditionUnknown
}

func NMCReconcilerNodePredicate() predicate.Predicate {
	return predicate.And(
		skipDeletions,
		filterRelevantNodeUpdates(),
	)
}

func ModuleReconcilerNodePredicate() predicate.Predicate {
	return predicate.And(
		skipDeletions,
		predicate.Or(nodeTaintsChanged, predicate.LabelChangedPredicate{}),
	)
}

func DevicePluginReconcilerNodePredicate() predicate.Predicate {
	return predicate.And(
		skipDeletions,
		nodeTaintsChanged,
	)
}

const workerNodeLabelKey = "node-role.kubernetes.io/worker"

// InitramfsModuleReconcilerNodePredicate admits a node create, and an update whose
// labels or taints changed. Status-only updates, deletions, and generic events do not.
func InitramfsModuleReconcilerNodePredicate() predicate.Predicate {
	return predicate.And(
		skipDeletions,
		predicate.Or(nodeTaintsChanged, predicate.LabelChangedPredicate{}),
		predicate.Funcs{
			GenericFunc: func(event.GenericEvent) bool { return false },
		},
	)
}

func ModuleReconcileBuildPredicate() predicate.Predicate {
	return predicate.And(
		skipDeletions,
		skipCreations,
		moduleBuildSuccess,
	)
}

// NodeKernelReconcilePredicate will queue the request in the following cases:
// CREATE: always, as we need to make sure we add a new entry to 'kernelToOS' mapping
// UPDATE: only if the kernel version or the os image version changed
// DELETE: never
func KernelDTKReconcilerPredicate() predicate.Predicate {
	return predicate.Funcs{
		UpdateFunc: func(e event.UpdateEvent) bool {
			kernelVersionChanged := e.ObjectNew.(*v1.Node).Status.NodeInfo.KernelVersion != e.ObjectOld.(*v1.Node).Status.NodeInfo.KernelVersion
			osImageChanged := e.ObjectNew.(*v1.Node).Status.NodeInfo.OSImage != e.ObjectOld.(*v1.Node).Status.NodeInfo.OSImage
			return kernelVersionChanged || osImageChanged
		},
		DeleteFunc: func(e event.DeleteEvent) bool {
			return false
		},
	}
}

func (f *Filter) ImageStreamReconcilerPredicate() predicate.Predicate {
	return predicate.Funcs{
		UpdateFunc: func(e event.UpdateEvent) bool {
			newTags := map[string]string{}
			oldTags := map[string]string{}
			for _, t := range e.ObjectNew.(*imagev1.ImageStream).Spec.Tags {
				newTags[t.Name] = t.From.Name
			}
			for _, t := range e.ObjectOld.(*imagev1.ImageStream).Spec.Tags {
				oldTags[t.Name] = t.From.Name
			}
			return !reflect.DeepEqual(newTags, oldTags)
		},
	}
}

func ModuleReconcileMICPredicate() predicate.Predicate {
	return predicate.And(
		skipCreations,
		skipDeletions,
	)
}

// InitramfsModuleReconcilerMICPredicate reconciles an InitramfsModule when its
// ModuleImagesConfig status changes, so the reconciler can check image existence
// without waiting inside handleMIC. Creates, deletes, and spec-only updates do not.
func InitramfsModuleReconcilerMICPredicate() predicate.Predicate {
	return predicate.Funcs{
		CreateFunc:  func(event.CreateEvent) bool { return false },
		DeleteFunc:  func(event.DeleteEvent) bool { return false },
		GenericFunc: func(event.GenericEvent) bool { return false },
		UpdateFunc: func(e event.UpdateEvent) bool {
			oldMIC, ok := e.ObjectOld.(*kmmv1beta1.ModuleImagesConfig)
			if !ok {
				return false
			}
			newMIC, ok := e.ObjectNew.(*kmmv1beta1.ModuleImagesConfig)
			if !ok {
				return false
			}
			return !reflect.DeepEqual(oldMIC.Status, newMIC.Status)
		},
	}
}

func NodeUpdateKernelChangedPredicate() predicate.Predicate {
	return predicate.Funcs{
		UpdateFunc: func(updateEvent event.UpdateEvent) bool {
			oldNode, ok := updateEvent.ObjectOld.(*v1.Node)
			if !ok {
				return false
			}

			newNode, ok := updateEvent.ObjectNew.(*v1.Node)
			if !ok {
				return false
			}

			return oldNode.Status.NodeInfo.KernelVersion != newNode.Status.NodeInfo.KernelVersion
		},
	}
}

// FindInitramfsModulesForNode enqueues the cluster's single InitramfsModule for a node
// whose labels changed. Reconciliation then selects nodes with spec.selector.
func (f *Filter) FindInitramfsModulesForNode(ctx context.Context, obj client.Object) []reconcile.Request {
	logger := ctrl.LoggerFrom(ctx).WithValues("node", obj.GetName())
	logger.Info("Listing the InitramfsModule for node")

	irms := kmmv1beta1.InitramfsModuleList{}
	if err := f.client.List(ctx, &irms); err != nil {
		logger.Error(err, "could not list InitramfsModules")
		return nil
	}
	if len(irms.Items) == 0 {
		return nil
	}

	irm := irms.Items[0]
	return []reconcile.Request{{
		NamespacedName: types.NamespacedName{Name: irm.Name, Namespace: irm.Namespace},
	}}
}

// FindInitramfsModulesForSecret enqueues InitramfsModules whose pull credentials
// are affected by a Secret change. The cluster pull secret is shared by every
// InitramfsModule; kmod credentials are either explicitly referenced by the CR
// or referenced by the namespace's builder ServiceAccount.
func (f *Filter) FindInitramfsModulesForSecret(ctx context.Context, obj client.Object) []reconcile.Request {
	secret, ok := obj.(*v1.Secret)
	if !ok {
		return nil
	}

	logger := ctrl.LoggerFrom(ctx).WithValues("secret", secret.Namespace+"/"+secret.Name)
	var irms kmmv1beta1.InitramfsModuleList
	if err := f.client.List(ctx, &irms); err != nil {
		logger.Error(err, "could not list InitramfsModules")
		return nil
	}

	requests := make([]reconcile.Request, 0, len(irms.Items))
	for i := range irms.Items {
		irm := &irms.Items[i]
		if secret.Namespace == constants.ClusterPullSecretNamespace && secret.Name == constants.ClusterPullSecretName {
			requests = append(requests, reconcile.Request{NamespacedName: types.NamespacedName{Name: irm.Name, Namespace: irm.Namespace}})
			continue
		}

		if irm.Spec.ImageRepoSecret != nil && irm.Spec.ImageRepoSecret.Name != "" {
			if irm.Namespace == secret.Namespace && irm.Spec.ImageRepoSecret.Name == secret.Name {
				requests = append(requests, reconcile.Request{NamespacedName: types.NamespacedName{Name: irm.Name, Namespace: irm.Namespace}})
			}
			continue
		}

		serviceAccount := &v1.ServiceAccount{}
		serviceAccountKey := client.ObjectKey{Namespace: irm.Namespace, Name: constants.OCPBuilderServiceAccountName}
		if err := f.client.Get(ctx, serviceAccountKey, serviceAccount); err != nil {
			logger.Error(err, "could not get InitramfsModule builder ServiceAccount", "namespace", irm.Namespace)
			continue
		}
		for _, ref := range serviceAccount.ImagePullSecrets {
			if ref.Name == secret.Name && strings.HasPrefix(ref.Name, constants.BuilderDockercfgPrefix) {
				requests = append(requests, reconcile.Request{NamespacedName: types.NamespacedName{Name: irm.Name, Namespace: irm.Namespace}})
				break
			}
		}
	}

	sort.Slice(requests, func(i, j int) bool {
		if requests[i].Namespace == requests[j].Namespace {
			return requests[i].Name < requests[j].Name
		}
		return requests[i].Namespace < requests[j].Namespace
	})
	return requests
}

// InitramfsModuleReconcilerServiceAccountPredicate admits ServiceAccount
// changes that can alter the builder image-pull credentials.
func InitramfsModuleReconcilerServiceAccountPredicate() predicate.Predicate {
	return predicate.Funcs{
		CreateFunc:  func(event.CreateEvent) bool { return true },
		DeleteFunc:  func(event.DeleteEvent) bool { return true },
		GenericFunc: func(event.GenericEvent) bool { return false },
		UpdateFunc: func(e event.UpdateEvent) bool {
			oldSA, ok := e.ObjectOld.(*v1.ServiceAccount)
			if !ok {
				return false
			}
			newSA, ok := e.ObjectNew.(*v1.ServiceAccount)
			if !ok {
				return false
			}
			return !reflect.DeepEqual(oldSA.ImagePullSecrets, newSA.ImagePullSecrets)
		},
	}
}

// FindInitramfsModulesForServiceAccount enqueues modules affected by a
// builder ServiceAccount change. The MCO builder credentials are shared by
// every module, while a namespace builder only affects modules that use the
// namespace's internal-registry credentials.
func (f *Filter) FindInitramfsModulesForServiceAccount(ctx context.Context, obj client.Object) []reconcile.Request {
	serviceAccount, ok := obj.(*v1.ServiceAccount)
	if !ok || serviceAccount.Name != constants.OCPBuilderServiceAccountName {
		return nil
	}

	var irms kmmv1beta1.InitramfsModuleList
	if err := f.client.List(ctx, &irms); err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "could not list InitramfsModules")
		return nil
	}

	requests := make([]reconcile.Request, 0, len(irms.Items))
	for i := range irms.Items {
		irm := &irms.Items[i]
		if serviceAccount.Namespace != mcfg.MachineConfigOperatorNS && irm.Namespace != serviceAccount.Namespace {
			continue
		}
		if serviceAccount.Namespace != mcfg.MachineConfigOperatorNS && irm.Spec.ImageRepoSecret != nil && irm.Spec.ImageRepoSecret.Name != "" {
			continue
		}
		requests = append(requests, reconcile.Request{NamespacedName: types.NamespacedName{Name: irm.Name, Namespace: irm.Namespace}})
	}

	sort.Slice(requests, func(i, j int) bool {
		if requests[i].Namespace == requests[j].Namespace {
			return requests[i].Name < requests[j].Name
		}
		return requests[i].Namespace < requests[j].Namespace
	})
	return requests
}

func (f *Filter) FindModulesForNode(ctx context.Context, node client.Object) []reconcile.Request {
	logger := ctrl.LoggerFrom(ctx).WithValues("node", node.GetName())

	reqs := make([]reconcile.Request, 0)

	logger.Info("Listing all modules")

	mods := kmmv1beta1.ModuleList{}

	if err := f.client.List(context.Background(), &mods); err != nil {
		logger.Error(err, "could not list modules")
		return reqs
	}

	logger.Info("Listed modules", "count", len(mods.Items))

	for _, mod := range mods.Items {
		logger := logger.WithValues("module name", mod.Name)

		logger.V(1).Info("Processing module")

		moduleSelectorMatchNode, err := utils.IsObjectSelectedByLabels(node.GetLabels(), mod.Spec.Selector)
		if err != nil {
			logger.Error(err, "could not determine if node is selected by module", "node", node.GetName(), "module", mod.Name)
			return reqs
		}

		if !moduleSelectorMatchNode {
			logger.V(1).Info("Node labels do not match the module's selector; skipping")
			continue
		}

		nsn := types.NamespacedName{Name: mod.Name, Namespace: mod.Namespace}

		reqs = append(reqs, reconcile.Request{NamespacedName: nsn})
	}

	logger.Info("Adding reconciliation requests", "count", len(reqs))
	logger.V(1).Info("New requests", "requests", reqs)

	return reqs
}

// FindModulesForNMCNodeChange finds the modules that are affected by node changes that result
// in ModuleReconcilerNodePredicate predicate. First it find all the Module that can run on the node, based
// on the Modules' Selector field and on node's labels. Then, in case NMC for the node exists, it adds all the
// Modules already set in NMC ( in case they were not added in a previous step).
func (f *Filter) FindModulesForNMCNodeChange(ctx context.Context, node client.Object) []reconcile.Request {
	logger := ctrl.LoggerFrom(ctx).WithValues("node", node.GetName())

	logger.Info("Listing all modules")

	mods := kmmv1beta1.ModuleList{}

	err := f.client.List(ctx, &mods)
	if err != nil {
		logger.Error(err, "could not list modules")
		return nil
	}

	logger.Info("Listed modules", "count", len(mods.Items))

	reqSet := sets.New[reconcile.Request]()

	for _, mod := range mods.Items {
		logger := logger.WithValues("module name", mod.Name)

		logger.V(1).Info("Processing module")

		moduleSelectorMatchNode, err := utils.IsObjectSelectedByLabels(node.GetLabels(), mod.Spec.Selector)
		if err != nil {
			logger.Error(err, "could not determine if node is selected by module", "node", node.GetName(), "module", mod.Name)
			continue
		}

		if !moduleSelectorMatchNode {
			logger.V(1).Info("Node labels do not match the module's selector; skipping")
			continue
		}

		nsn := types.NamespacedName{Name: mod.Name, Namespace: mod.Namespace}

		reqSet.Insert(reconcile.Request{NamespacedName: nsn})
	}

	nms, err := f.nmcHelper.Get(ctx, node.GetName())
	if err != nil {
		return reqSet.UnsortedList()
	}

	// go over modules of NodeModulesConfig and add them to request if they are not there already
	for _, mod := range nms.Spec.Modules {
		nsn := types.NamespacedName{Name: mod.Name, Namespace: mod.Namespace}
		reqSet.Insert(reconcile.Request{NamespacedName: nsn})
	}

	reqs := reqSet.UnsortedList()

	logger.Info("Adding reconciliation requests", "count", len(reqs))
	logger.V(1).Info("New requests", "requests", reqs)

	return reqs
}

func (f *Filter) FindManagedClusterModulesForCluster(ctx context.Context, cluster client.Object) []reconcile.Request {
	logger := ctrl.LoggerFrom(ctx).WithValues("managedcluster", cluster.GetName())

	reqs := make([]reconcile.Request, 0)

	logger.Info("Listing all ManagedClusterModules")

	mods := hubv1beta1.ManagedClusterModuleList{}

	if err := f.client.List(context.Background(), &mods); err != nil {
		logger.Error(err, "could not list ManagedClusterModules")
		return reqs
	}

	logger.Info("Listed ManagedClusterModules", "count", len(mods.Items))

	for _, mod := range mods.Items {
		logger := logger.WithValues("ManagedClusterModule name", mod.Name)

		logger.V(1).Info("Processing ManagedClusterModule")

		mcmSelectorMatchCluster, err := utils.IsObjectSelectedByLabels(cluster.GetLabels(), mod.Spec.Selector)
		if err != nil {
			logger.Error(err, "could not determine if cluster is selected by ManagedClusterModule", "node", cluster.GetName(), "module", mod.Name)
			return reqs
		}

		if !mcmSelectorMatchCluster {
			logger.V(1).Info("Cluster labels do not match the ManagedClusterModule's selector; skipping")
			continue
		}

		nsn := types.NamespacedName{Name: mod.Name}

		reqs = append(reqs, reconcile.Request{NamespacedName: nsn})
	}

	logger.Info("Adding reconciliation requests", "count", len(reqs))
	logger.V(1).Info("New requests", "requests", reqs)

	return reqs
}

func (f *Filter) ManagedClusterModuleReconcilerManagedClusterPredicate() predicate.Predicate {
	return predicate.Or(
		predicate.LabelChangedPredicate{},
		kmmClusterClaimChanged,
	)
}

func (f *Filter) EnqueueAllPreflightValidations(ctx context.Context, mod client.Object) []reconcile.Request {
	reqs := make([]reconcile.Request, 0)

	logger := ctrl.LoggerFrom(ctx).WithValues("module", mod.GetName())
	logger.Info("Listing all preflights")
	preflights := kmmv1beta1.PreflightValidationList{}
	if err := f.client.List(context.Background(), &preflights); err != nil {
		logger.Error(err, "could not list preflights")
		return reqs
	}

	for _, preflight := range preflights.Items {
		// skip the preflight being deleted
		if preflight.GetDeletionTimestamp() != nil {
			continue
		}
		nsn := types.NamespacedName{Name: preflight.Name, Namespace: preflight.Namespace}
		reqs = append(reqs, reconcile.Request{NamespacedName: nsn})
	}
	return reqs
}

// DeletingPredicate returns a predicate that returns true if the object is being deleted.
func DeletingPredicate() predicate.Predicate {
	return predicate.NewPredicateFuncs(func(object client.Object) bool {
		return !object.GetDeletionTimestamp().IsZero()
	})
}

func MatchesNamespacedNamePredicate(nsn types.NamespacedName) predicate.Predicate {
	return predicate.NewPredicateFuncs(func(object client.Object) bool {
		return object.GetName() == nsn.Name && object.GetNamespace() == nsn.Namespace
	})
}

// PodReadinessChangedPredicate returns a predicate for Update events that only returns true if the Ready condition
// changed.
func PodReadinessChangedPredicate(logger logr.Logger) predicate.Predicate {
	return predicate.Funcs{
		UpdateFunc: func(e event.UpdateEvent) bool {
			oldPod, ok := e.ObjectOld.(*v1.Pod)
			if !ok {
				logger.Info("Old object is not a pod", "object", e.ObjectOld)
				return true
			}

			newPod, ok := e.ObjectNew.(*v1.Pod)
			if !ok {
				logger.Info("New object is not a pod", "object", e.ObjectNew)
				return true
			}

			return podutils.IsPodReady(oldPod) != podutils.IsPodReady(newPod)
		},
	}
}

func PreflightReconcilerUpdatePredicate() predicate.Predicate {
	return predicate.GenerationChangedPredicate{}
}

func PreflightOCPReconcilerUpdatePredicate() predicate.Predicate {
	return predicate.GenerationChangedPredicate{}
}

func NodeLabelModuleVersionUpdatePredicate(logger logr.Logger) predicate.Predicate {
	return predicate.Funcs{
		UpdateFunc: func(e event.UpdateEvent) bool {
			oldNode, ok := e.ObjectOld.(*v1.Node)
			if !ok {
				logger.Info("Old object is not a node", "object", e.ObjectOld)
				return true
			}

			newNode, ok := e.ObjectNew.(*v1.Node)
			if !ok {
				logger.Info("New object is not a node", "object", e.ObjectNew)
				return true
			}

			oldNodeVersionLabels := utils.GetNodesVersionLabels(oldNode.Labels)
			newNodeVersionLabels := utils.GetNodesVersionLabels(newNode.Labels)
			return !reflect.DeepEqual(oldNodeVersionLabels, newNodeVersionLabels)
		},
	}
}

func SkipDeletions() predicate.Predicate {
	return skipDeletions
}
