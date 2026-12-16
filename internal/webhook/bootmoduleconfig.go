package webhook

import (
	"context"
	"fmt"

	kmmv1beta1 "github.com/rh-ecosystem-edge/kernel-module-management/api/v1beta1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

// BootModuleConfigValidator applies the same namespace restriction as the Module webhook.
type BootModuleConfigValidator struct {
	namespaceAllowlist
}

func (v *BootModuleConfigValidator) SetupWebhookWithManager(mgr ctrl.Manager, configMap types.NamespacedName) error {
	v.namespaceAllowlist = newNamespaceAllowlist(mgr, configMap)
	return ctrl.NewWebhookManagedBy(mgr).
		For(&kmmv1beta1.BootModuleConfig{}).
		WithValidator(v).
		Complete()
}

//+kubebuilder:webhook:path=/validate-kmm-sigs-x-k8s-io-v1beta1-bootmoduleconfig,mutating=false,failurePolicy=fail,sideEffects=None,groups=kmm.sigs.x-k8s.io,resources=bootmoduleconfigs,verbs=create;update,versions=v1beta1,name=vbootmoduleconfig.kb.io,admissionReviewVersions=v1

func (v *BootModuleConfigValidator) ValidateCreate(ctx context.Context, obj runtime.Object) (admission.Warnings, error) {
	return nil, v.validate(ctx, obj)
}

func (v *BootModuleConfigValidator) ValidateUpdate(ctx context.Context, _, newObj runtime.Object) (admission.Warnings, error) {
	return nil, v.validate(ctx, newObj)
}

func (v *BootModuleConfigValidator) ValidateDelete(context.Context, runtime.Object) (admission.Warnings, error) {
	return nil, NotImplemented
}

func (v *BootModuleConfigValidator) validate(ctx context.Context, obj runtime.Object) error {
	bmc, ok := obj.(*kmmv1beta1.BootModuleConfig)
	if !ok {
		return fmt.Errorf("bad type for the object; expected %T, got %T", bmc, obj)
	}
	return v.validateNamespace(ctx, bmc.Namespace)
}
