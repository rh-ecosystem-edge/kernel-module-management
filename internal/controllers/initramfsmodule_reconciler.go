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
	"slices"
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

type initramfsModuleReconciler struct {
	helper initramfsModuleReconcilerHelper
	filter *filter.Filter
	dtkTag string
}

func NewInitramfsModuleReconciler(
	client client.Client,
	micAPI mic.MIC,
	nodeAPI node.Node,
	mcfgAPI mcfg.MCFG,
	filter *filter.Filter,
	kernelOsDtkMapping syncronizedmap.KernelOsDtkMapping,
	dtkTag string,
) *initramfsModuleReconciler {
	return &initramfsModuleReconciler{
		helper: newInitramfsModuleReconcilerHelper(client, micAPI, nodeAPI, mcfgAPI, kernelOsDtkMapping),
		filter: filter,
		dtkTag: dtkTag,
	}
}

// SetupWithManager sets up the controller with the Manager.
func (r *initramfsModuleReconciler) SetupWithManager(mgr ctrl.Manager) error {
	dtkPredicate := filter.InitramfsModuleReconcilerDTKPredicate(r.dtkTag)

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
			builder.WithPredicates(dtkPredicate),
		).
		Watches(
			&mcfgv1.MachineOSConfig{},
			handler.EnqueueRequestsFromMapFunc(r.filter.FindInitramfsModulesForMachineOSConfig),
			builder.WithPredicates(filter.InitramfsModuleReconcilerMachineOSConfigPredicate()),
		).
		Named(InitramfsModuleReconcilerName).
		Complete(reconcile.AsReconciler[*kmmv1beta1.InitramfsModule](mgr.GetClient(), r))
}

func (r *initramfsModuleReconciler) Reconcile(ctx context.Context, irm *kmmv1beta1.InitramfsModule) (ctrl.Result, error) {
	res := ctrl.Result{}
	if irm.GetDeletionTimestamp() != nil {
		return res, r.helper.finalize(ctx, irm)
	}

	if err := r.helper.handleFinalizer(ctx, irm); err != nil {
		return res, err
	}

	kernel, err := r.helper.resolveTargetKernel(ctx, r.dtkTag)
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
	// Ready-label failures must not block building or rolling out the image;
	// they are retried via the returned error on a subsequent reconcile.
	var readyLabelsErr error
	if err = r.helper.handleReadyLabels(ctx, irm, nodes); err != nil {
		readyLabelsErr = err
		log.FromContext(ctx).Error(err, "could not update the initramfs ready labels; continuing with the reconcile")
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
		return res, readyLabelsErr
	}
	if err = r.helper.handleMachineConfigPool(ctx, irm); err != nil {
		return res, err
	}
	pullSecretName, pushSecretName, err := r.helper.handleMachineOSConfigSecrets(ctx, irm)
	if err != nil {
		return res, err
	}
	if err = r.helper.handleMachineOSConfig(ctx, irm, kernel, pullSecretName, pushSecretName); err != nil {
		return res, err
	}
	return res, readyLabelsErr
}

//go:generate mockgen -source=initramfsmodule_reconciler.go -package=controllers -destination=mock_initramfsmodule_reconciler.go initramfsModuleReconcilerHelper

type initramfsModuleReconcilerHelper interface {
	handleFinalizer(ctx context.Context, irm *kmmv1beta1.InitramfsModule) error
	resolveTargetKernel(ctx context.Context, dtkTag string) (string, error)
	listSelectedNodes(ctx context.Context, irm *kmmv1beta1.InitramfsModule) ([]v1.Node, error)
	handleNodeLabels(ctx context.Context, irm *kmmv1beta1.InitramfsModule, nodes []v1.Node) error
	handleReadyLabels(ctx context.Context, irm *kmmv1beta1.InitramfsModule, selectedNodes []v1.Node) error
	handleMIC(ctx context.Context, irm *kmmv1beta1.InitramfsModule, kernelVersion string) error
	isKmodImageReady(ctx context.Context, irm *kmmv1beta1.InitramfsModule, kernelVersion string) (bool, error)
	finalize(ctx context.Context, irm *kmmv1beta1.InitramfsModule) error
	handleMachineConfigPool(ctx context.Context, irm *kmmv1beta1.InitramfsModule) error
	handleMachineOSConfigSecrets(ctx context.Context, irm *kmmv1beta1.InitramfsModule) (string, string, error)
	handleMachineOSConfig(ctx context.Context, irm *kmmv1beta1.InitramfsModule, kernelVersion, pullSecretName, pushSecretName string) error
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

func (h *initramfsModuleReconcilerHelperImpl) resolveTargetKernel(ctx context.Context, dtkTag string) (string, error) {
	key := client.ObjectKey{Namespace: constants.DTKImageStreamNamespace, Name: constants.DTKImageStreamName}
	var stream imagev1.ImageStream
	if err := h.client.Get(ctx, key, &stream); err != nil {
		return "", fmt.Errorf("get Driver Toolkit ImageStream %s: %w", key, err)
	}

	osVersion, err := targetRHCOSVersion(&stream, dtkTag)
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
	if selectedKernel == "" {
		log.FromContext(ctx).Info("Waiting for a default kernel matching the Driver Toolkit image",
			"tag", dtkTag, "osImageVersion", osVersion, "retryAfter", targetKernelRetry)
	}
	return selectedKernel, nil
}

func targetRHCOSVersion(stream *imagev1.ImageStream, dtkTag string) (string, error) {
	reference := utils.CurrentImageStreamTag(stream, dtkTag).DockerImageReference
	if reference == "" {
		return "", fmt.Errorf("Driver Toolkit ImageStream has no current image for tag %q", dtkTag)
	}

	var target string
	for _, tag := range stream.Status.Tags {
		if tag.Tag == "" || osVersionRegexp.FindString(tag.Tag) != tag.Tag || len(tag.Items) == 0 ||
			tag.Items[0].DockerImageReference != reference {
			continue
		}
		if target != "" {
			return "", fmt.Errorf("multiple RHCOS tags match Driver Toolkit tag %q", dtkTag)
		}
		target = tag.Tag
	}
	if target == "" {
		return "", fmt.Errorf("no RHCOS tag matches Driver Toolkit tag %q", dtkTag)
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

// handleFinalizer adds the InitramfsModule finalizer. It is a separate step:
// unlike the MachineConfigPool and MachineOSConfig, the InitramfsModule object
// itself is owned by the user, so the finalizer is what lets finalize clean up
// node labels before the object disappears.
func (h *initramfsModuleReconcilerHelperImpl) handleFinalizer(ctx context.Context, irm *kmmv1beta1.InitramfsModule) error {
	if h.client == nil || controllerutil.ContainsFinalizer(irm, constants.InitramfsModuleFinalizer) {
		return nil
	}
	original := irm.DeepCopy()
	controllerutil.AddFinalizer(irm, constants.InitramfsModuleFinalizer)
	if err := h.client.Patch(ctx, irm, client.MergeFrom(original)); err != nil {
		return fmt.Errorf("could not add InitramfsModule finalizer: %w", err)
	}
	return nil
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

func (h *initramfsModuleReconcilerHelperImpl) handleReadyLabels(ctx context.Context, irm *kmmv1beta1.InitramfsModule, selectedNodes []v1.Node) error {
	if h.client == nil || h.nodeAPI == nil {
		return nil
	}

	// Individual failures are accumulated, not returned: a broken node or a
	// missing MachineOSConfig must not stop other nodes from being updated.
	// Callers receive errors.Join(...) so the reconcile is retried and the
	// labels converge on a subsequent pass.
	var errs []error

	// MachineOSConfig.status.currentImagePullSpec is advanced by the Machine
	// Config Operator only after a layered image built from this object has
	// completed successfully, so every spec ever observed here is treated as a
	// successfully built image. Nodes still booted into an older successful
	// image stay ready while a newer one rolls out.
	successfulImagePullSpecs := slices.Clone(irm.Status.SuccessfulImagePullSpecs)
	mosc := &mcfgv1.MachineOSConfig{}
	err := h.client.Get(ctx, client.ObjectKey{Name: mcfg.InitramfsMachineOSConfigName}, mosc)
	if err != nil && !apierrors.IsNotFound(err) {
		errs = append(errs, fmt.Errorf("could not get MachineOSConfig %s: %w", mcfg.InitramfsMachineOSConfigName, err))
	}
	if err == nil {
		if !mcfg.IsInitramfsModuleOwner(mosc, irm) {
			log.FromContext(ctx).V(2).Info(
				"MachineOSConfig stamp does not match this InitramfsModule; skipping image import",
				"machineOSConfig", mcfg.InitramfsMachineOSConfigName,
				"initramfsModule", client.ObjectKeyFromObject(irm),
			)
		} else if mosc.Status.CurrentImagePullSpec != "" && !slices.Contains(successfulImagePullSpecs, string(mosc.Status.CurrentImagePullSpec)) {
			successfulImagePullSpecs = append(successfulImagePullSpecs, string(mosc.Status.CurrentImagePullSpec))
		}
	}

	if !slices.Equal(irm.Status.SuccessfulImagePullSpecs, successfulImagePullSpecs) {
		original := irm.DeepCopy()
		irm.Status.SuccessfulImagePullSpecs = successfulImagePullSpecs
		if err := h.client.Status().Patch(ctx, irm, client.MergeFrom(original)); err != nil {
			errs = append(errs, fmt.Errorf("could not update InitramfsModule status: %w", err))
		}
	}

	allNodes, err := h.nodeAPI.GetAllNodesBySelector(ctx, nil)
	if err != nil {
		errs = append(errs, fmt.Errorf("could not list nodes for initramfs ready labels: %w", err))
		return errors.Join(errs...)
	}

	selected := make(map[string]struct{}, len(selectedNodes))
	for i := range selectedNodes {
		selected[selectedNodes[i].Name] = struct{}{}
	}
	readyLabel := utils.GetInitramfsModuleReadyNodeLabel(irm.Namespace, irm.Name)
	for i := range allNodes {
		n := &allNodes[i]
		_, isSelected := selected[n.Name]
		ready := isSelected && slices.Contains(successfulImagePullSpecs, n.Annotations[mcfg.MachineConfigCurrentImageAnnotation])

		var updateErr error
		if ready {
			updateErr = h.nodeAPI.UpdateLabels(ctx, n, map[string]string{readyLabel: ""}, nil)
		} else {
			updateErr = h.nodeAPI.UpdateLabels(ctx, n, nil, map[string]string{readyLabel: ""})
		}
		if updateErr == nil {
			continue
		}
		if apierrors.IsNotFound(updateErr) {
			// The node disappeared after the list; nothing to label.
			continue
		}
		errs = append(errs, fmt.Errorf("could not update initramfs ready label on node %s: %w", n.Name, updateErr))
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

func (h *initramfsModuleReconcilerHelperImpl) finalize(ctx context.Context, irm *kmmv1beta1.InitramfsModule) error {
	var errs []error
	sharedResourcesCanBeDeleted := h.client == nil
	keepInitramfsRoleLabel := false
	roleLabelCanBeRemoved := h.client == nil

	if h.client != nil {
		activeModules, err := h.activeInitramfsModules(ctx, irm)
		if err != nil {
			errs = append(errs, fmt.Errorf("could not list InitramfsModules while finalizing: %w", err))
		} else {
			sharedResourcesCanBeDeleted = len(activeModules) == 0
			for i := range activeModules {
				if len(activeModules[i].Spec.Selector) == 0 {
					keepInitramfsRoleLabel = true
					break
				}
			}
			roleLabelCanBeRemoved = !keepInitramfsRoleLabel
		}
	}

	if h.nodeAPI != nil {
		nodes, err := h.nodeAPI.GetAllNodesBySelector(ctx, nil)
		if err != nil {
			errs = append(errs, fmt.Errorf("could not list nodes while finalizing InitramfsModule: %w", err))
		} else {
			readyLabel := utils.GetInitramfsModuleReadyNodeLabel(irm.Namespace, irm.Name)
			labelsToRemove := map[string]string{readyLabel: ""}
			if len(irm.Spec.Selector) == 0 && roleLabelCanBeRemoved {
				labelsToRemove[mcfg.InitramfsNodeRoleLabel] = ""
			}
			for i := range nodes {
				if err := h.nodeAPI.UpdateLabels(ctx, &nodes[i], nil, labelsToRemove); err != nil && !apierrors.IsNotFound(err) {
					errs = append(errs, fmt.Errorf("could not remove initramfs labels from node %s: %w", nodes[i].Name, err))
				}
			}
		}
	}

	if h.client != nil && sharedResourcesCanBeDeleted {
		resources := []struct {
			kind string
			obj  client.Object
		}{
			{kind: "MachineOSConfig", obj: &mcfgv1.MachineOSConfig{ObjectMeta: metav1.ObjectMeta{Name: mcfg.InitramfsMachineOSConfigName}}},
			{kind: "MachineConfigPool", obj: &mcfgv1.MachineConfigPool{ObjectMeta: metav1.ObjectMeta{Name: mcfg.InitramfsPoolName}}},
		}
		for _, resource := range resources {
			if err := h.deleteInitramfsResource(ctx, irm, resource.kind, resource.obj); err != nil {
				errs = append(errs, err)
			}
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}

	if h.client == nil || !controllerutil.ContainsFinalizer(irm, constants.InitramfsModuleFinalizer) {
		return nil
	}
	original := irm.DeepCopy()
	controllerutil.RemoveFinalizer(irm, constants.InitramfsModuleFinalizer)
	if err := h.client.Patch(ctx, irm, client.MergeFrom(original)); err != nil {
		return fmt.Errorf("could not remove InitramfsModule finalizer: %w", err)
	}
	return nil
}

func (h *initramfsModuleReconcilerHelperImpl) activeInitramfsModules(ctx context.Context, irm *kmmv1beta1.InitramfsModule) ([]kmmv1beta1.InitramfsModule, error) {
	var list kmmv1beta1.InitramfsModuleList
	if err := h.client.List(ctx, &list); err != nil {
		return nil, err
	}

	active := make([]kmmv1beta1.InitramfsModule, 0, len(list.Items))
	for i := range list.Items {
		module := &list.Items[i]
		if module.Namespace == irm.Namespace && module.Name == irm.Name {
			continue
		}
		if module.DeletionTimestamp == nil {
			active = append(active, *module.DeepCopy())
		}
	}
	return active, nil
}

func (h *initramfsModuleReconcilerHelperImpl) deleteInitramfsResource(ctx context.Context, irm *kmmv1beta1.InitramfsModule, kind string, obj client.Object) error {
	key := client.ObjectKey{Name: obj.GetName()}
	if err := h.client.Get(ctx, key, obj); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("could not get %s %s while finalizing InitramfsModule: %w", kind, key.Name, err)
	}
	if initramfsResourceBelongsToOtherModule(obj, irm) {
		log.FromContext(ctx).V(2).Info(
			"Shared initramfs resource has a different owner stamp; skipping deletion",
			"resourceKind", kind,
			"resourceName", key.Name,
			"initramfsModule", client.ObjectKeyFromObject(irm),
		)
		return nil
	}
	if err := h.client.Delete(ctx, obj); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("could not delete %s %s while finalizing InitramfsModule: %w", kind, key.Name, err)
	}
	return nil
}

func initramfsResourceBelongsToOtherModule(obj client.Object, irm *kmmv1beta1.InitramfsModule) bool {
	annotations := obj.GetAnnotations()
	if len(annotations) == 0 {
		return false
	}

	ownerNamespace := annotations[mcfg.InitramfsModuleNamespaceAnnotation]
	ownerName := annotations[mcfg.InitramfsModuleNameAnnotation]
	ownerUID := annotations[mcfg.InitramfsModuleUIDAnnotation]
	if ownerNamespace == "" && ownerName == "" && ownerUID == "" {
		return false
	}

	return ownerNamespace != irm.Namespace ||
		ownerName != irm.Name ||
		(ownerUID != "" && ownerUID != string(irm.UID))
}

func (h *initramfsModuleReconcilerHelperImpl) handleMachineConfigPool(ctx context.Context, irm *kmmv1beta1.InitramfsModule) error {
	pool := &mcfgv1.MachineConfigPool{ObjectMeta: metav1.ObjectMeta{Name: mcfg.InitramfsPoolName}}
	_, err := controllerutil.CreateOrPatch(ctx, h.client, pool, func() error {
		h.mcfgAPI.UpdateInitramfsPool(pool, irm)
		return nil
	})
	return err
}

func (h *initramfsModuleReconcilerHelperImpl) handleMachineOSConfig(ctx context.Context, irm *kmmv1beta1.InitramfsModule, kernelVersion, pullSecretName, pushSecretName string) error {
	mosc := &mcfgv1.MachineOSConfig{ObjectMeta: metav1.ObjectMeta{Name: mcfg.InitramfsMachineOSConfigName}}
	image := initramfsImageName(irm, kernelVersion)
	_, err := controllerutil.CreateOrPatch(ctx, h.client, mosc, func() error {
		return h.mcfgAPI.UpdateInitramfsMachineOSConfig(mosc, irm, image, kernelVersion, pullSecretName, pushSecretName)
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
