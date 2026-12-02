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
	"errors"
	"fmt"
	"strings"
	"time"

	imagev1 "github.com/openshift/api/image/v1"
	mcfgv1 "github.com/openshift/api/machineconfiguration/v1"
	kmmv1beta1 "github.com/rh-ecosystem-edge/kernel-module-management/api/v1beta1"
	"github.com/rh-ecosystem-edge/kernel-module-management/internal/constants"
	"github.com/rh-ecosystem-edge/kernel-module-management/internal/filter"
	"github.com/rh-ecosystem-edge/kernel-module-management/internal/mcfg"
	"github.com/rh-ecosystem-edge/kernel-module-management/internal/mic"
	"github.com/rh-ecosystem-edge/kernel-module-management/internal/node"
	"github.com/rh-ecosystem-edge/kernel-module-management/internal/syncronizedmap"
	"github.com/rh-ecosystem-edge/kernel-module-management/internal/utils"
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

const targetKernelRetry = 20 * time.Second

// +kubebuilder:rbac:groups=kmm.sigs.x-k8s.io,resources=initramfsmodules,verbs=get;list;patch;update;watch
// +kubebuilder:rbac:groups=kmm.sigs.x-k8s.io,resources=initramfsmodules/status,verbs=get;patch;update
// +kubebuilder:rbac:groups=kmm.sigs.x-k8s.io,resources=initramfsmodules/finalizers,verbs=update
// +kubebuilder:rbac:groups=kmm.sigs.x-k8s.io,resources=moduleimagesconfigs,verbs=create;get;list;patch;watch
// +kubebuilder:rbac:groups=machineconfiguration.openshift.io,resources=machineosconfigs,verbs=create;get;list;patch;watch
// +kubebuilder:rbac:groups=machineconfiguration.openshift.io,resources=machineconfigpools,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=core,resources=nodes,verbs=get;list;patch;watch
// +kubebuilder:rbac:groups=core,resources=secrets,verbs=get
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
	kernelOsDtkMapping syncronizedmap.KernelOsDtkMapping,
) *initramfsModuleReconciler {
	return &initramfsModuleReconciler{
		helper: newInitramfsModuleReconcilerHelper(client, micAPI, nodeAPI, mcfgAPI, kernelOsDtkMapping),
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
			&imagev1.ImageStream{},
			handler.EnqueueRequestsFromMapFunc(r.filter.FindInitramfsModulesForDTK),
			builder.WithPredicates(filter.InitramfsModuleReconcilerDTKPredicate()),
		).
		Named(InitramfsModuleReconcilerName).
		Complete(reconcile.AsReconciler[*kmmv1beta1.InitramfsModule](mgr.GetClient(), r))
}

func (r *initramfsModuleReconciler) Reconcile(ctx context.Context, irm *kmmv1beta1.InitramfsModule) (ctrl.Result, error) {
	res := ctrl.Result{}
	if irm.GetDeletionTimestamp() != nil {
		return res, r.helper.finalize(ctx, irm)
	}

	kernel, err := r.helper.resolveTargetKernel(ctx)
	if err != nil {
		return res, err
	}
	if kernel == "" {
		return ctrl.Result{RequeueAfter: targetKernelRetry}, nil
	}

	nodes, err := r.helper.listSelectedNodes(ctx, irm)
	if err != nil {
		return res, err
	}

	if err = r.helper.handleNodeLabels(ctx, irm, nodes); err != nil {
		return res, err
	}

	if err = r.helper.handleMIC(ctx, irm, kernel); err != nil {
		return res, err
	}
	ready, err := r.helper.isKmodImageReady(ctx, irm, kernel)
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
	pullSecretName, pushSecretName, err := r.helper.handleMachineOSConfigSecrets(ctx, irm)
	if err != nil {
		return res, err
	}
	if err = r.helper.handleMachineOSConfig(ctx, irm, pullSecretName, pushSecretName); err != nil {
		return res, err
	}
	return res, nil
}

//go:generate mockgen -source=initramfsmodule_reconciler.go -package=controllers -destination=mock_initramfsmodule_reconciler.go initramfsModuleReconcilerHelper

type initramfsModuleReconcilerHelper interface {
	resolveTargetKernel(ctx context.Context) (string, error)
	listSelectedNodes(ctx context.Context, irm *kmmv1beta1.InitramfsModule) ([]v1.Node, error)
	handleNodeLabels(ctx context.Context, irm *kmmv1beta1.InitramfsModule, nodes []v1.Node) error
	handleMIC(ctx context.Context, irm *kmmv1beta1.InitramfsModule, kernelVersion string) error
	isKmodImageReady(ctx context.Context, irm *kmmv1beta1.InitramfsModule, kernelVersion string) (bool, error)
	finalize(ctx context.Context, irm *kmmv1beta1.InitramfsModule) error
	handleMachineConfigPool(ctx context.Context, irm *kmmv1beta1.InitramfsModule) error
	handleMachineOSConfigSecrets(ctx context.Context, irm *kmmv1beta1.InitramfsModule) (string, string, error)
	handleMachineOSConfig(ctx context.Context, irm *kmmv1beta1.InitramfsModule, pullSecretName, pushSecretName string) error
}

type initramfsModuleReconcilerHelperImpl struct {
	client             client.Client
	micAPI             mic.MIC
	nodeAPI            node.Node
	mcfgAPI            mcfg.MCFG
	kernelOsDtkMapping syncronizedmap.KernelOsDtkMapping
}

func newInitramfsModuleReconcilerHelper(
	cl client.Client,
	micAPI mic.MIC,
	nodeAPI node.Node,
	mcfgAPI mcfg.MCFG,
	kernelOsDtkMapping syncronizedmap.KernelOsDtkMapping,
) initramfsModuleReconcilerHelper {
	return &initramfsModuleReconcilerHelperImpl{
		client:             cl,
		micAPI:             micAPI,
		nodeAPI:            nodeAPI,
		mcfgAPI:            mcfgAPI,
		kernelOsDtkMapping: kernelOsDtkMapping,
	}
}

func (h *initramfsModuleReconcilerHelperImpl) resolveTargetKernel(ctx context.Context) (string, error) {
	key := client.ObjectKey{Namespace: constants.DTKImageStreamNamespace, Name: constants.DTKImageStreamName}
	var stream imagev1.ImageStream
	if err := h.client.Get(ctx, key, &stream); err != nil {
		return "", fmt.Errorf("get Driver Toolkit ImageStream %s: %w", key, err)
	}

	osVersion, err := targetRHCOSVersion(&stream)
	if err != nil {
		return "", err
	}

	var selectedKernel string
	for _, kernel := range h.kernelOsDtkMapping.KernelsForOS(osVersion) {
		kernelRelease, _, _ := strings.Cut(kernel, "+")
		if kernel == "" || strings.HasSuffix(kernel, "+rt") || strings.HasSuffix(kernelRelease, ".aarch64") {
			continue
		}
		if selectedKernel != "" {
			return "", fmt.Errorf("multiple default kernels match RHCOS %s", osVersion)
		}
		selectedKernel = kernel
	}
	return selectedKernel, nil
}

func targetRHCOSVersion(stream *imagev1.ImageStream) (string, error) {
	latestReference := utils.CurrentImageStreamTag(stream, "latest").DockerImageReference
	if latestReference == "" {
		return "", errors.New("Driver Toolkit ImageStream has no current latest image")
	}

	var target string
	for _, tag := range stream.Status.Tags {
		if tag.Tag == "" || osVersionRegexp.FindString(tag.Tag) != tag.Tag || len(tag.Items) == 0 ||
			tag.Items[0].DockerImageReference != latestReference {
			continue
		}
		if target != "" {
			return "", errors.New("multiple RHCOS tags match the latest Driver Toolkit image")
		}
		target = tag.Tag
	}
	if target == "" {
		return "", errors.New("no RHCOS tag matches the latest Driver Toolkit image")
	}
	return target, nil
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

func (h *initramfsModuleReconcilerHelperImpl) handleMIC(ctx context.Context, irm *kmmv1beta1.InitramfsModule, kernelVersion string) error {
	image := kmmv1beta1.ModuleImageSpec{
		Image:         initramfsImageName(irm, kernelVersion),
		KernelVersion: kernelVersion,
		Build:         irm.Spec.Build,
		Sign:          irm.Spec.Sign,
		DirName:       irm.Spec.DirName,
	}
	return h.micAPI.CreateOrPatch(
		ctx,
		initramfsMICName(irm),
		irm.Namespace,
		[]kmmv1beta1.ModuleImageSpec{image},
		irm.Spec.ImageRepoSecret,
		"",
		true,
		nil,
		nil,
		irm,
	)
}

func (h *initramfsModuleReconcilerHelperImpl) isKmodImageReady(ctx context.Context, irm *kmmv1beta1.InitramfsModule, kernelVersion string) (bool, error) {
	micObj := &kmmv1beta1.ModuleImagesConfig{}
	key := client.ObjectKey{Name: initramfsMICName(irm), Namespace: irm.Namespace}
	err := h.client.Get(ctx, key, micObj)
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("get ModuleImagesConfig %s: %w", key, err)
	}
	image := initramfsImageName(irm, kernelVersion)
	imageStatus := h.micAPI.GetImageState(micObj, image)
	return imageStatus == kmmv1beta1.ImageExists, nil
}

func initramfsImageName(irm *kmmv1beta1.InitramfsModule, kernelVersion string) string {
	return irm.Spec.ContainerImage + "-" + strings.ReplaceAll(kernelVersion, "+", "-")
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

func (h *initramfsModuleReconcilerHelperImpl) handleMachineOSConfig(ctx context.Context, irm *kmmv1beta1.InitramfsModule, pullSecretName, pushSecretName string) error {
	mosc := &mcfgv1.MachineOSConfig{ObjectMeta: metav1.ObjectMeta{Name: mcfg.InitramfsMachineOSConfigName}}
	_, err := controllerutil.CreateOrPatch(ctx, h.client, mosc, func() error {
		if err := h.mcfgAPI.UpdateInitramfsMachineOSConfig(mosc, irm); err != nil {
			return err
		}
		mosc.Spec.BaseImagePullSecret = &mcfgv1.ImageSecretObjectReference{Name: pullSecretName}
		mosc.Spec.RenderedImagePushSecret = mcfgv1.ImageSecretObjectReference{Name: pushSecretName}
		return nil
	})
	return err
}

func (h *initramfsModuleReconcilerHelperImpl) handleMachineOSConfigSecrets(ctx context.Context, irm *kmmv1beta1.InitramfsModule) (string, string, error) {
	clusterPullSecret := &v1.Secret{}
	if err := h.client.Get(ctx, client.ObjectKey{Namespace: constants.ClusterPullSecretNamespace, Name: constants.ClusterPullSecretName}, clusterPullSecret); err != nil {
		return "", "", fmt.Errorf("failed to get cluster pull secret %s/%s: %w", constants.ClusterPullSecretNamespace, constants.ClusterPullSecretName, err)
	}

	kmodPullSecret, err := mcfg.KmodPullSecret(ctx, h.client, irm)
	if err != nil {
		return "", "", err
	}

	pushSecretName, err := mcfg.BuilderPullSecretName(ctx, h.client, mcfg.MachineConfigOperatorNS)
	if err != nil {
		return "", "", err
	}

	merged, err := mcfg.MergeDockerConfigSecrets(clusterPullSecret, kmodPullSecret)
	if err != nil {
		return "", "", err
	}

	mergedSecret := &v1.Secret{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      mcfg.InitramfsPullSecretName,
			Namespace: mcfg.MachineConfigOperatorNS,
		},
		Type: v1.SecretTypeDockerConfigJson,
		Data: map[string][]byte{v1.DockerConfigJsonKey: merged},
	}
	if err := h.client.Patch(ctx, mergedSecret, client.Apply, client.FieldOwner("kmm-initramfs")); err != nil {
		return "", "", fmt.Errorf("failed to apply pull secret %s/%s: %w", mergedSecret.Namespace, mergedSecret.Name, err)
	}

	return mcfg.InitramfsPullSecretName, pushSecretName, nil
}
