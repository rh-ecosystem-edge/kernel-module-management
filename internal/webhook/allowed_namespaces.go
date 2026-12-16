package webhook

import (
	"context"
	"fmt"
	"slices"

	"github.com/rh-ecosystem-edge/kernel-module-management/internal/config"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type namespaceAllowlist struct {
	configReader client.Reader
	configMap    types.NamespacedName
}

func newNamespaceAllowlist(mgr ctrl.Manager, configMap types.NamespacedName) namespaceAllowlist {
	// Read the latest override directly without starting a ConfigMap informer.
	return namespaceAllowlist{configReader: mgr.GetAPIReader(), configMap: configMap}
}

func (a *namespaceAllowlist) validateNamespace(ctx context.Context, namespace string) error {
	// The hub only validates the embedded Module spec of a cluster-scoped ManagedClusterModule.
	if a.configReader == nil {
		return nil
	}
	allowed, err := config.ReadAllowedNamespaces(ctx, a.configReader, a.configMap)
	if err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "Cannot read allowedNamespaces", "configMap", a.configMap)
		return apierrors.NewInternalError(fmt.Errorf("cannot read allowedNamespaces from ConfigMap %s", a.configMap))
	}
	if len(allowed) != 0 && !slices.Contains(allowed, namespace) {
		return fmt.Errorf("namespace %q is not in KMM's allowedNamespaces", namespace)
	}
	return nil
}
