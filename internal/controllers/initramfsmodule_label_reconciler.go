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

	mcfgv1 "github.com/openshift/api/machineconfiguration/v1"
	kmmv1beta1 "github.com/rh-ecosystem-edge/kernel-module-management/api/v1beta1"
	"github.com/rh-ecosystem-edge/kernel-module-management/internal/filter"
	"github.com/rh-ecosystem-edge/kernel-module-management/internal/mcfg"
	"github.com/rh-ecosystem-edge/kernel-module-management/internal/node"
	"github.com/rh-ecosystem-edge/kernel-module-management/internal/utils"
	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const InitramfsModuleLabelReconcilerName = "InitramfsModuleLabelReconciler"

const workerNodeLabelKey = "node-role.kubernetes.io/worker"

type initramfsModuleLabelReconciler struct {
	helper initramfsModuleLabelReconcilerHelper
	filter *filter.Filter
}

func NewInitramfsModuleLabelReconciler(
	client client.Client,
	nodeAPI node.Node,
	filter *filter.Filter,
) *initramfsModuleLabelReconciler {
	return &initramfsModuleLabelReconciler{
		helper: newInitramfsModuleLabelReconcilerHelper(client, nodeAPI),
		filter: filter,
	}
}

func (r *initramfsModuleLabelReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&kmmv1beta1.InitramfsModule{}).
		Watches(
			&v1.Node{},
			handler.EnqueueRequestsFromMapFunc(r.filter.FindInitramfsModulesForNode),
			builder.WithPredicates(filter.InitramfsModuleLabelReconcilerNodePredicate()),
		).
		Watches(
			&mcfgv1.MachineOSConfig{},
			handler.EnqueueRequestsFromMapFunc(r.filter.FindInitramfsModulesForMachineOSConfig),
			builder.WithPredicates(filter.InitramfsModuleLabelReconcilerMachineOSConfigPredicate()),
		).
		Named(InitramfsModuleLabelReconcilerName).
		Complete(reconcile.AsReconciler[*kmmv1beta1.InitramfsModule](mgr.GetClient(), r))
}

func (r *initramfsModuleLabelReconciler) Reconcile(ctx context.Context, irm *kmmv1beta1.InitramfsModule) (ctrl.Result, error) {
	// Finalization owns label removal. Do not re-add labels while the resource
	// is waiting for its finalizer to complete.
	if irm.GetDeletionTimestamp() != nil {
		return ctrl.Result{}, nil
	}

	nodes, err := r.helper.listSelectedNodes(ctx, irm)
	if err != nil {
		return ctrl.Result{}, err
	}

	if err := r.helper.handleNodeLabels(ctx, irm, nodes); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, r.helper.handleReadyLabels(ctx, irm, nodes)
}

type initramfsModuleLabelReconcilerHelper interface {
	listSelectedNodes(ctx context.Context, irm *kmmv1beta1.InitramfsModule) ([]v1.Node, error)
	handleNodeLabels(ctx context.Context, irm *kmmv1beta1.InitramfsModule, nodes []v1.Node) error
	handleReadyLabels(ctx context.Context, irm *kmmv1beta1.InitramfsModule, selectedNodes []v1.Node) error
	currentOwnerImage(ctx context.Context, mosc *mcfgv1.MachineOSConfig) (string, bool, error)
}

type initramfsModuleLabelReconcilerHelperImpl struct {
	client  client.Client
	nodeAPI node.Node
}

func newInitramfsModuleLabelReconcilerHelper(client client.Client, nodeAPI node.Node) initramfsModuleLabelReconcilerHelper {
	return &initramfsModuleLabelReconcilerHelperImpl{client: client, nodeAPI: nodeAPI}
}

func (h *initramfsModuleLabelReconcilerHelperImpl) listSelectedNodes(ctx context.Context, irm *kmmv1beta1.InitramfsModule) ([]v1.Node, error) {
	selector := irm.Spec.Selector
	if len(selector) == 0 {
		selector = map[string]string{workerNodeLabelKey: ""}
	}
	return h.nodeAPI.GetAllNodesBySelector(ctx, selector)
}

// handleNodeLabels adds node-role.kubernetes.io/initramfs to worker nodes when spec.selector is empty.
func (h *initramfsModuleLabelReconcilerHelperImpl) handleNodeLabels(ctx context.Context, irm *kmmv1beta1.InitramfsModule, nodes []v1.Node) error {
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

func (h *initramfsModuleLabelReconcilerHelperImpl) handleReadyLabels(ctx context.Context, irm *kmmv1beta1.InitramfsModule, selectedNodes []v1.Node) error {
	if h.client == nil || h.nodeAPI == nil {
		return nil
	}

	successfulImagePullSpecs, err := h.successfulImagePullSpecs(ctx, irm)
	if err != nil {
		return err
	}

	var errs []error
	if err := h.updateSuccessfulImagePullSpecs(ctx, irm, successfulImagePullSpecs); err != nil {
		errs = append(errs, err)
	}
	if err := h.updateReadyNodeLabels(ctx, irm, selectedNodes, successfulImagePullSpecs); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (h *initramfsModuleLabelReconcilerHelperImpl) successfulImagePullSpecs(ctx context.Context, irm *kmmv1beta1.InitramfsModule) ([]string, error) {
	successfulImagePullSpecs := slices.Clone(irm.Status.SuccessfulImagePullSpecs)
	mosc := &mcfgv1.MachineOSConfig{}
	err := h.client.Get(ctx, client.ObjectKey{Name: mcfg.InitramfsMachineOSConfigName}, mosc)
	if apierrors.IsNotFound(err) {
		return successfulImagePullSpecs, nil
	}
	if err != nil {
		return nil, fmt.Errorf("could not get MachineOSConfig %s: %w", mcfg.InitramfsMachineOSConfigName, err)
	}

	image, built, err := h.currentOwnerImage(ctx, mosc)
	if err != nil {
		return nil, err
	}
	if built && !slices.Contains(successfulImagePullSpecs, image) {
		successfulImagePullSpecs = append(successfulImagePullSpecs, image)
	}
	return successfulImagePullSpecs, nil
}

func (h *initramfsModuleLabelReconcilerHelperImpl) updateSuccessfulImagePullSpecs(ctx context.Context, irm *kmmv1beta1.InitramfsModule, successfulImagePullSpecs []string) error {
	if slices.Equal(irm.Status.SuccessfulImagePullSpecs, successfulImagePullSpecs) {
		return nil
	}

	original := irm.DeepCopy()
	irm.Status.SuccessfulImagePullSpecs = successfulImagePullSpecs
	if err := h.client.Status().Patch(ctx, irm, client.MergeFrom(original)); err != nil {
		return fmt.Errorf("could not update InitramfsModule status: %w", err)
	}
	return nil
}

func (h *initramfsModuleLabelReconcilerHelperImpl) updateReadyNodeLabels(ctx context.Context, irm *kmmv1beta1.InitramfsModule, selectedNodes []v1.Node, successfulImagePullSpecs []string) error {
	allNodes, err := h.nodeAPI.GetAllNodesBySelector(ctx, nil)
	if err != nil {
		return fmt.Errorf("could not list nodes for initramfs ready labels: %w", err)
	}

	selected := make(map[string]struct{}, len(selectedNodes))
	for i := range selectedNodes {
		selected[selectedNodes[i].Name] = struct{}{}
	}
	var errs []error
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
		if updateErr == nil || apierrors.IsNotFound(updateErr) {
			continue
		}
		errs = append(errs, fmt.Errorf("could not update initramfs ready label on node %s: %w", n.Name, updateErr))
	}
	return errors.Join(errs...)
}

// currentOwnerImage returns the current MachineOSConfig image only after the
// MachineOSBuild for the current MachineOSConfig spec has succeeded. The MCO
// intentionally keeps status.currentImagePullSpec pointing at the previous
// image while a replacement build is in progress.
func (h *initramfsModuleLabelReconcilerHelperImpl) currentOwnerImage(ctx context.Context, mosc *mcfgv1.MachineOSConfig) (string, bool, error) {
	if mosc.Generation == 0 || mosc.Status.ObservedGeneration != mosc.Generation ||
		mosc.Status.CurrentImagePullSpec == "" || mosc.Status.MachineOSBuild == nil {
		return "", false, nil
	}

	build := &mcfgv1.MachineOSBuild{}
	key := client.ObjectKey{Name: mosc.Status.MachineOSBuild.Name}
	if err := h.client.Get(ctx, key, build); err != nil {
		if apierrors.IsNotFound(err) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("could not get MachineOSBuild %s: %w", key.Name, err)
	}

	if build.Spec.MachineOSConfig.Name != mosc.Name ||
		build.Spec.RenderedImagePushSpec != mosc.Spec.RenderedImagePushSpec ||
		build.Status.DigestedImagePushSpec != mosc.Status.CurrentImagePullSpec ||
		!machineOSBuildSucceeded(build) {
		return "", false, nil
	}

	return string(mosc.Status.CurrentImagePullSpec), true, nil
}

func machineOSBuildSucceeded(build *mcfgv1.MachineOSBuild) bool {
	for _, condition := range build.Status.Conditions {
		if condition.Type == string(mcfgv1.MachineOSBuildSucceeded) && condition.Status == metav1.ConditionTrue {
			return true
		}
	}
	return false
}
