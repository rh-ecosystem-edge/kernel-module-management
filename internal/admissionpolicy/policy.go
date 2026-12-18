// Package admissionpolicy manages the KMM resource access policy on spoke clusters.
package admissionpolicy

import (
	"context"
	"fmt"
	"time"

	kmmv1beta1 "github.com/rh-ecosystem-edge/kernel-module-management/api/v1beta1"
	kmmmeta "github.com/rh-ecosystem-edge/kernel-module-management/internal/meta"
	admissionv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/klog/v2"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/manager"
)

const (
	// Use the same name and permissions as the customer-installed KCS policy.
	policyName = "kmm-resource-access"
	fieldOwner = "kmm-operator"
)

type reconciler struct {
	mgr               manager.Manager
	operatorNamespace string
	warned            bool
}

func apisAvailable(mapper meta.RESTMapper) (bool, error) {
	gv := admissionv1.SchemeGroupVersion
	for _, kind := range []string{"ValidatingAdmissionPolicy", "ValidatingAdmissionPolicyBinding"} {
		if _, err := mapper.RESTMapping(gv.WithKind(kind).GroupKind(), gv.Version); err != nil {
			if meta.IsNoMatchError(err) {
				return false, nil
			}
			return false, fmt.Errorf("discover %s: %w", kind, err)
		}
	}
	return true, nil
}

// Setup installs protection before starting the controllers. The leader also
// repairs deletions and drift without needing list/watch on cluster-wide policies.
func Setup(ctx context.Context, mgr manager.Manager, operatorNamespace string) error {
	r := &reconciler{mgr: mgr, operatorNamespace: operatorNamespace}
	if err := r.reconcile(ctx); err != nil {
		return err
	}
	return mgr.Add(manager.RunnableFunc(func(ctx context.Context) error {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-ticker.C:
				if err := r.reconcile(ctx); err != nil {
					log.FromContext(ctx).Error(err, "Failed to reconcile KMM resource access policy")
				}
			}
		}
	}))
}

func (r *reconciler) reconcile(ctx context.Context) error {
	supported, err := apisAvailable(r.mgr.GetRESTMapper())
	if err != nil {
		return err
	}
	if supported {
		r.warned = false
		return ensurePolicy(ctx, r.mgr.GetAPIReader(), r.mgr.GetClient())
	}

	// Keep checking for a cluster upgrade without emitting a warning every minute.
	if !r.warned {
		const message = "Skipping " + policyName + " because the cluster does not serve both " +
			"ValidatingAdmissionPolicy and ValidatingAdmissionPolicyBinding in admissionregistration.k8s.io/v1. " +
			"KMM will not enforce the additional namespace permissions for Module and BootModuleConfig writes."
		klog.Warning(message)
		deployment := &corev1.ObjectReference{
			APIVersion: "apps/v1",
			Kind:       "Deployment",
			Namespace:  r.operatorNamespace,
			Name:       "kmm-operator-controller",
		}
		r.mgr.GetEventRecorderFor("kmm").Event(deployment, corev1.EventTypeWarning, "ValidatingAdmissionPolicyUnavailable", message)
		r.warned = true
	}
	return nil
}

func ensurePolicy(ctx context.Context, reader client.Reader, writer client.Writer) error {
	policy := &admissionv1.ValidatingAdmissionPolicy{
		TypeMeta: metav1.TypeMeta{APIVersion: admissionv1.SchemeGroupVersion.String(), Kind: "ValidatingAdmissionPolicy"},
	}
	if err := ensure(ctx, reader, writer, policy, func() {
		policy.Spec = policySpec()
	}); err != nil {
		return fmt.Errorf("reconcile ValidatingAdmissionPolicy %s: %w", policyName, err)
	}

	binding := &admissionv1.ValidatingAdmissionPolicyBinding{
		TypeMeta: metav1.TypeMeta{APIVersion: admissionv1.SchemeGroupVersion.String(), Kind: "ValidatingAdmissionPolicyBinding"},
	}
	if err := ensure(ctx, reader, writer, binding, func() {
		binding.Spec = admissionv1.ValidatingAdmissionPolicyBindingSpec{
			PolicyName:        policyName,
			ValidationActions: []admissionv1.ValidationAction{admissionv1.Deny, admissionv1.Audit},
		}
	}); err != nil {
		return fmt.Errorf("reconcile ValidatingAdmissionPolicyBinding %s: %w", policyName, err)
	}
	return nil
}

func policySpec() admissionv1.ValidatingAdmissionPolicySpec {
	rule := admissionv1.RuleWithOperations{
		Operations: []admissionv1.OperationType{admissionv1.Create, admissionv1.Update},
		Rule: admissionv1.Rule{
			APIGroups:   []string{kmmv1beta1.GroupVersion.Group},
			APIVersions: []string{"*"},
			Resources:   []string{"modules", "bootmoduleconfigs"},
			Scope:       ptr.To(admissionv1.NamespacedScope),
		},
	}
	return admissionv1.ValidatingAdmissionPolicySpec{
		FailurePolicy: ptr.To(admissionv1.Fail),
		MatchConstraints: &admissionv1.MatchResources{
			// Include API defaults so a second reconciliation is a no-op.
			MatchPolicy:       ptr.To(admissionv1.Equivalent),
			NamespaceSelector: &metav1.LabelSelector{},
			ObjectSelector:    &metav1.LabelSelector{},
			ResourceRules:     []admissionv1.NamedRuleWithOperations{{RuleWithOperations: rule}},
		},
		Validations: []admissionv1.Validation{
			validation("modules", "Module", "manage-kmm-modules"),
			validation("bootmoduleconfigs", "BootModuleConfig", "manage-kmm-bootmoduleconfigs"),
		},
	}
}

func validation(resource, kind, verb string) admissionv1.Validation {
	return admissionv1.Validation{
		Expression: fmt.Sprintf("request.resource.resource != '%s' || authorizer.group('').resource('namespaces').name(request.namespace).check('%s').allowed()", resource, verb),
		Reason:     ptr.To(metav1.StatusReasonForbidden),
		Message:    fmt.Sprintf("Managing a %s requires %s on this namespace.", kind, verb),
	}
}

func ensure(ctx context.Context, reader client.Reader, writer client.Writer, obj client.Object, setSpec func()) error {
	err := reader.Get(ctx, client.ObjectKey{Name: policyName}, obj)
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	before := obj.DeepCopyObject().(client.Object)
	obj.SetName(policyName)
	kmmmeta.SetLabel(obj, "app.kubernetes.io/managed-by", fieldOwner)
	setSpec()

	if apierrors.IsNotFound(err) {
		// A named apply allows RBAC to restrict creation to this one object.
		return writer.Patch(ctx, obj, client.Apply, client.FieldOwner(fieldOwner))
	}
	if equality.Semantic.DeepEqual(before, obj) {
		return nil
	}
	// Replace the KCS binding's actions in place. Applying a set would merge
	// Warn with Deny, which Kubernetes rejects. Keep unrelated metadata.
	patch := client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{})
	return writer.Patch(ctx, obj, patch, client.FieldOwner(fieldOwner))
}
