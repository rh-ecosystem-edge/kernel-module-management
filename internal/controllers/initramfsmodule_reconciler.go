/*
Copyright 2022.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controllers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	mcfgv1 "github.com/openshift/api/machineconfiguration/v1"
	kmmv1beta1 "github.com/rh-ecosystem-edge/kernel-module-management/api/v1beta1"
	"github.com/rh-ecosystem-edge/kernel-module-management/internal/constants"
	"github.com/rh-ecosystem-edge/kernel-module-management/internal/filter"
	"github.com/rh-ecosystem-edge/kernel-module-management/internal/mcfg"
	"github.com/rh-ecosystem-edge/kernel-module-management/internal/mic"
	"github.com/rh-ecosystem-edge/kernel-module-management/internal/node"
	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const InitramfsModuleReconcilerName = "InitramfsModuleReconciler"

const workerNodeLabelKey = "node-role.kubernetes.io/worker"

// +kubebuilder:rbac:groups=kmm.sigs.x-k8s.io,resources=initramfsmodules,verbs=get;list;patch;update;watch
// +kubebuilder:rbac:groups=kmm.sigs.x-k8s.io,resources=initramfsmodules/status,verbs=get;patch;update
// +kubebuilder:rbac:groups=kmm.sigs.x-k8s.io,resources=initramfsmodules/finalizers,verbs=update
// +kubebuilder:rbac:groups=kmm.sigs.x-k8s.io,resources=moduleimagesconfigs,verbs=create;get;list;patch;watch
// +kubebuilder:rbac:groups=machineconfiguration.openshift.io,resources=machineosconfigs,verbs=create;get;list;patch;watch
// +kubebuilder:rbac:groups=machineconfiguration.openshift.io,resources=machineconfigpools,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=core,resources=nodes,verbs=get;list;patch;watch
// +kubebuilder:rbac:groups=core,resources=secrets,verbs=get;list;watch;create;patch
// +kubebuilder:rbac:groups=core,resources=serviceaccounts,verbs=get

type initramfsModuleReconciler struct {
	helper initramfsModuleReconcilerHelper
	filter *filter.Filter
}

func NewInitramfsModuleReconciler(
	client client.Client,
	micAPI mic.MIC,
	nodeAPI node.Node,
	mcfgAPI mcfg.MCFG,
	filter *filter.Filter,
) *initramfsModuleReconciler {
	return &initramfsModuleReconciler{
		helper: newInitramfsModuleReconcilerHelper(client, micAPI, nodeAPI, mcfgAPI),
		filter: filter,
	}
}

// SetupWithManager sets up the controller with the Manager.
func (r *initramfsModuleReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&kmmv1beta1.InitramfsModule{}).
		Owns(&kmmv1beta1.ModuleImagesConfig{}, builder.WithPredicates(filter.InitramfsModuleReconcilerMICPredicate())).
		Watches(
			&v1.Node{},
			handler.EnqueueRequestsFromMapFunc(r.filter.FindInitramfsModulesForNode),
			builder.WithPredicates(filter.InitramfsModuleReconcilerNodePredicate()),
		).
		Watches(
			&v1.Secret{},
			handler.EnqueueRequestsFromMapFunc(r.filter.FindInitramfsModulesForSecret),
		).
		Watches(
			&v1.ServiceAccount{},
			handler.EnqueueRequestsFromMapFunc(r.filter.FindInitramfsModulesForServiceAccount),
			builder.WithPredicates(filter.InitramfsModuleReconcilerServiceAccountPredicate()),
		).
		Named(InitramfsModuleReconcilerName).
		Complete(reconcile.AsReconciler[*kmmv1beta1.InitramfsModule](mgr.GetClient(), r))
}

func (r *initramfsModuleReconciler) Reconcile(ctx context.Context, irm *kmmv1beta1.InitramfsModule) (ctrl.Result, error) {
	res := ctrl.Result{}
	if irm.GetDeletionTimestamp() != nil {
		return res, r.helper.finalize(ctx, irm)
	}

	nodes, err := r.helper.listSelectedNodes(ctx, irm)
	if err != nil {
		return res, err
	}

	if err = r.helper.handleNodeLabels(ctx, irm, nodes); err != nil {
		return res, err
	}

	if err = r.helper.handleMIC(ctx, irm, nodes); err != nil {
		return res, err
	}
	ready, err := r.helper.areImagesReady(ctx, irm)
	if err != nil {
		return res, err
	}
	if !ready {
		log.FromContext(ctx).Info("container image is not present yet; skipping MachineConfigPool and MachineOSConfig")
		return res, nil
	}
	if err = r.helper.handleMachineConfigPool(ctx, irm); err != nil {
		return res, err
	}
	if err = r.helper.handleMachineOSConfig(ctx, irm); err != nil {
		return res, err
	}
	return res, nil
}

//go:generate mockgen -source=initramfsmodule_reconciler.go -package=controllers -destination=mock_initramfsmodule_reconciler.go initramfsModuleReconcilerHelper

type initramfsModuleReconcilerHelper interface {
	listSelectedNodes(ctx context.Context, irm *kmmv1beta1.InitramfsModule) ([]v1.Node, error)
	handleNodeLabels(ctx context.Context, irm *kmmv1beta1.InitramfsModule, nodes []v1.Node) error
	handleMIC(ctx context.Context, irm *kmmv1beta1.InitramfsModule, nodes []v1.Node) error
	areImagesReady(ctx context.Context, irm *kmmv1beta1.InitramfsModule) (bool, error)
	finalize(ctx context.Context, irm *kmmv1beta1.InitramfsModule) error
	handleMachineConfigPool(ctx context.Context, irm *kmmv1beta1.InitramfsModule) error
	handleMachineOSConfig(ctx context.Context, irm *kmmv1beta1.InitramfsModule) error
}

type initramfsModuleReconcilerHelperImpl struct {
	client  client.Client
	micAPI  mic.MIC
	nodeAPI node.Node
	mcfgAPI mcfg.MCFG
}

func newInitramfsModuleReconcilerHelper(cl client.Client, micAPI mic.MIC, nodeAPI node.Node, mcfgAPI mcfg.MCFG) initramfsModuleReconcilerHelper {
	return &initramfsModuleReconcilerHelperImpl{
		client:  cl,
		micAPI:  micAPI,
		nodeAPI: nodeAPI,
		mcfgAPI: mcfgAPI,
	}
}

func (h *initramfsModuleReconcilerHelperImpl) listSelectedNodes(ctx context.Context, irm *kmmv1beta1.InitramfsModule) ([]v1.Node, error) {
	selector := irm.Spec.Selector
	if len(selector) == 0 {
		selector = map[string]string{workerNodeLabelKey: ""}
	}
	return h.nodeAPI.GetAllNodesBySelector(ctx, selector)
}

// handleNodeLabels adds node-role.kubernetes.io/initramfs to worker nodes when spec.selector is empty.
func (h *initramfsModuleReconcilerHelperImpl) handleNodeLabels(ctx context.Context, irm *kmmv1beta1.InitramfsModule, nodes []v1.Node) error {
	if len(irm.Spec.Selector) > 0 {
		return nil
	}
	roleLabel := map[string]string{mcfg.InitramfsNodeRoleLabel: ""}
	var errs []error
	for i := range nodes {
		n := &nodes[i]
		if err := h.nodeAPI.UpdateLabels(ctx, n, roleLabel, nil); err != nil {
			errs = append(errs, fmt.Errorf("could not add initramfs role label to node %s: %v", n.Name, err))
		}
	}
	return errors.Join(errs...)
}

func (h *initramfsModuleReconcilerHelperImpl) handleMIC(ctx context.Context, irm *kmmv1beta1.InitramfsModule, nodes []v1.Node) error {
	seen := make(map[string]struct{}, len(nodes))
	kernels := make([]string, 0, len(nodes))
	for i := range nodes {
		kernel := strings.ReplaceAll(nodes[i].Status.NodeInfo.KernelVersion, "+", "-")
		if kernel == "" {
			continue
		}
		if _, ok := seen[kernel]; ok {
			continue
		}
		seen[kernel] = struct{}{}
		kernels = append(kernels, kernel)
	}
	if len(kernels) == 0 {
		return nil
	}
	sort.Strings(kernels)

	images := make([]kmmv1beta1.ModuleImageSpec, 0, len(kernels))
	for _, kernel := range kernels {
		images = append(images, kmmv1beta1.ModuleImageSpec{
			Image:         irm.Spec.ContainerImage + "-" + kernel,
			KernelVersion: kernel,
			Build:         irm.Spec.Build,
			Sign:          irm.Spec.Sign,
			DirName:       irm.Spec.DirName,
		})
	}
	return h.micAPI.CreateOrPatch(
		ctx,
		initramfsMICName(irm),
		irm.Namespace,
		images,
		irm.Spec.ImageRepoSecret,
		"",
		true,
		nil,
		nil,
		irm,
	)
}

func (h *initramfsModuleReconcilerHelperImpl) areImagesReady(ctx context.Context, irm *kmmv1beta1.InitramfsModule) (bool, error) {
	micObj := &kmmv1beta1.ModuleImagesConfig{}
	key := client.ObjectKey{Name: initramfsMICName(irm), Namespace: irm.Namespace}
	err := h.client.Get(ctx, key, micObj)
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("failed to get ModuleImagesConfig %s/%s: %v", irm.Namespace, key.Name, err)
	}
	return h.micAPI.DoAllImagesExist(micObj), nil
}

func initramfsMICName(irm *kmmv1beta1.InitramfsModule) string {
	return "irm-" + irm.Name
}

func (h *initramfsModuleReconcilerHelperImpl) finalize(context.Context, *kmmv1beta1.InitramfsModule) error {
	return nil
}

func (h *initramfsModuleReconcilerHelperImpl) handleMachineConfigPool(ctx context.Context, irm *kmmv1beta1.InitramfsModule) error {
	pool := &mcfgv1.MachineConfigPool{ObjectMeta: metav1.ObjectMeta{Name: mcfg.InitramfsPoolName}}
	_, err := controllerutil.CreateOrPatch(ctx, h.client, pool, func() error {
		h.mcfgAPI.UpdateInitramfsPool(pool, irm)
		return nil
	})
	return err
}

func (h *initramfsModuleReconcilerHelperImpl) handleMachineOSConfig(ctx context.Context, irm *kmmv1beta1.InitramfsModule) error {
	pullSecretName, pushSecretName, err := h.ensureMachineOSConfigSecrets(ctx, irm)
	if err != nil {
		return err
	}

	mosc := &mcfgv1.MachineOSConfig{ObjectMeta: metav1.ObjectMeta{Name: mcfg.InitramfsMachineOSConfigName}}
	_, err = controllerutil.CreateOrPatch(ctx, h.client, mosc, func() error {
		if err := h.mcfgAPI.UpdateInitramfsMachineOSConfig(mosc, irm); err != nil {
			return err
		}
		mosc.Spec.BaseImagePullSecret = &mcfgv1.ImageSecretObjectReference{Name: pullSecretName}
		mosc.Spec.RenderedImagePushSecret = mcfgv1.ImageSecretObjectReference{Name: pushSecretName}
		return nil
	})
	return err
}

func (h *initramfsModuleReconcilerHelperImpl) ensureMachineOSConfigSecrets(ctx context.Context, irm *kmmv1beta1.InitramfsModule) (string, string, error) {
	clusterPullSecret := &v1.Secret{}
	if err := h.client.Get(ctx, client.ObjectKey{Namespace: constants.ClusterPullSecretNamespace, Name: constants.ClusterPullSecretName}, clusterPullSecret); err != nil {
		return "", "", fmt.Errorf("failed to get cluster pull secret %s/%s: %w", constants.ClusterPullSecretNamespace, constants.ClusterPullSecretName, err)
	}

	kmodPullSecret, err := h.kmodPullSecret(ctx, irm)
	if err != nil {
		return "", "", err
	}

	pushSecretName, err := h.builderPullSecretName(ctx, mcfg.MachineConfigOperatorNS)
	if err != nil {
		return "", "", err
	}

	merged, err := mergeDockerConfigSecrets(clusterPullSecret, kmodPullSecret)
	if err != nil {
		return "", "", err
	}

	mergedSecret := &v1.Secret{ObjectMeta: metav1.ObjectMeta{
		Name:      mcfg.InitramfsPullSecretName,
		Namespace: mcfg.MachineConfigOperatorNS,
	}}
	if _, err := controllerutil.CreateOrPatch(ctx, h.client, mergedSecret, func() error {
		mergedSecret.Type = v1.SecretTypeDockerConfigJson
		mergedSecret.Data = map[string][]byte{v1.DockerConfigJsonKey: merged}
		return nil
	}); err != nil {
		return "", "", fmt.Errorf("failed to create or update pull secret %s/%s: %w", mergedSecret.Namespace, mergedSecret.Name, err)
	}

	return mcfg.InitramfsPullSecretName, pushSecretName, nil
}

func (h *initramfsModuleReconcilerHelperImpl) kmodPullSecret(ctx context.Context, irm *kmmv1beta1.InitramfsModule) (*v1.Secret, error) {
	if irm.Spec.ImageRepoSecret != nil && irm.Spec.ImageRepoSecret.Name != "" {
		secret := &v1.Secret{}
		key := client.ObjectKey{Namespace: irm.Namespace, Name: irm.Spec.ImageRepoSecret.Name}
		if err := h.client.Get(ctx, key, secret); err != nil {
			return nil, fmt.Errorf("failed to get kmod pull secret %s/%s: %w", key.Namespace, key.Name, err)
		}
		return secret, nil
	}

	secretName, err := h.builderPullSecretName(ctx, irm.Namespace)
	if err != nil {
		return nil, err
	}
	secret := &v1.Secret{}
	key := client.ObjectKey{Namespace: irm.Namespace, Name: secretName}
	if err := h.client.Get(ctx, key, secret); err != nil {
		return nil, fmt.Errorf("failed to get builder pull secret %s/%s: %w", key.Namespace, key.Name, err)
	}
	return secret, nil
}

func (h *initramfsModuleReconcilerHelperImpl) builderPullSecretName(ctx context.Context, namespace string) (string, error) {
	sa := &v1.ServiceAccount{}
	key := client.ObjectKey{Namespace: namespace, Name: constants.OCPBuilderServiceAccountName}
	if err := h.client.Get(ctx, key, sa); err != nil {
		return "", fmt.Errorf("failed to get builder service account %s/%s: %w", key.Namespace, key.Name, err)
	}

	names := make([]string, 0, len(sa.ImagePullSecrets))
	for _, ref := range sa.ImagePullSecrets {
		if strings.HasPrefix(ref.Name, constants.BuilderDockercfgPrefix) {
			names = append(names, ref.Name)
		}
	}
	if len(names) == 0 {
		return "", fmt.Errorf("builder service account %s/%s has no %s image pull secret", key.Namespace, key.Name, constants.BuilderDockercfgPrefix)
	}
	sort.Strings(names)
	return names[0], nil
}

func mergeDockerConfigSecrets(base, override *v1.Secret) ([]byte, error) {
	baseAuths, err := dockerConfigAuths(base)
	if err != nil {
		return nil, err
	}
	overrideAuths, err := dockerConfigAuths(override)
	if err != nil {
		return nil, err
	}
	for registry, auth := range overrideAuths {
		baseAuths[registry] = auth
	}
	return json.Marshal(struct {
		Auths map[string]json.RawMessage `json:"auths"`
	}{Auths: baseAuths})
}

func dockerConfigAuths(secret *v1.Secret) (map[string]json.RawMessage, error) {
	if raw := secret.Data[v1.DockerConfigJsonKey]; len(raw) > 0 {
		var config struct {
			Auths map[string]json.RawMessage `json:"auths"`
		}
		if err := json.Unmarshal(raw, &config); err != nil {
			return nil, fmt.Errorf("secret %s/%s has invalid %s data: %w", secret.Namespace, secret.Name, v1.DockerConfigJsonKey, err)
		}
		if config.Auths == nil {
			return map[string]json.RawMessage{}, nil
		}
		return config.Auths, nil
	}

	if raw := secret.Data[v1.DockerConfigKey]; len(raw) > 0 {
		var auths map[string]json.RawMessage
		if err := json.Unmarshal(raw, &auths); err != nil {
			return nil, fmt.Errorf("secret %s/%s has invalid %s data: %w", secret.Namespace, secret.Name, v1.DockerConfigKey, err)
		}
		if auths == nil {
			return map[string]json.RawMessage{}, nil
		}
		return auths, nil
	}

	return nil, fmt.Errorf("secret %s/%s has no %s or %s data", secret.Namespace, secret.Name, v1.DockerConfigJsonKey, v1.DockerConfigKey)
}
