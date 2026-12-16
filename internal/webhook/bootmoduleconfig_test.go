package webhook

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	kmmv1beta1 "github.com/rh-ecosystem-edge/kernel-module-management/api/v1beta1"
	"github.com/rh-ecosystem-edge/kernel-module-management/internal/client"
	"github.com/rh-ecosystem-edge/kernel-module-management/internal/constants"
	"go.uber.org/mock/gomock"
	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

var _ = Describe("BootModuleConfigValidator", func() {
	ctx := context.Background()
	key := types.NamespacedName{Namespace: "openshift-kmm", Name: "custom-kmm-config"}
	var (
		reader    *client.MockClient
		validator *BootModuleConfigValidator
		bmc       *kmmv1beta1.BootModuleConfig
	)

	BeforeEach(func() {
		reader = client.NewMockClient(gomock.NewController(GinkgoT()))
		validator = &BootModuleConfigValidator{namespaceAllowlist{configReader: reader, configMap: key}}
		bmc = &kmmv1beta1.BootModuleConfig{ObjectMeta: metav1.ObjectMeta{Name: "boot", Namespace: "hardware"}}
	})

	expectConfig := func(yaml string) {
		reader.EXPECT().Get(ctx, key, gomock.AssignableToTypeOf(&v1.ConfigMap{})).
			SetArg(2, v1.ConfigMap{Data: map[string]string{"controller_config.yaml": yaml}})
	}

	It("applies the current list to each create and update", func() {
		expectConfig("allowedNamespaces: [hardware-extra]")
		_, err := validator.ValidateCreate(ctx, bmc)
		Expect(err).To(MatchError(ContainSubstring(`namespace "hardware" is not in KMM's allowedNamespaces`)))

		expectConfig("allowedNamespaces: [hardware]")
		_, err = validator.ValidateCreate(ctx, bmc)
		Expect(err).NotTo(HaveOccurred())

		expectConfig("allowedNamespaces: [drivers]")
		_, err = validator.ValidateUpdate(ctx, bmc, bmc.DeepCopy())
		Expect(err).To(MatchError(ContainSubstring("allowedNamespaces")))

		expectConfig("allowedNamespaces: []")
		_, err = validator.ValidateUpdate(ctx, bmc, bmc.DeepCopy())
		Expect(err).NotTo(HaveOccurred())
	})

	It("rejects writes when the configuration is invalid", func() {
		expectConfig("allowedNamespaces: ['*']")
		_, err := validator.ValidateCreate(ctx, bmc)
		Expect(apierrors.IsInternalError(err)).To(BeTrue())
	})

	It("blocks finalizer removal until the namespace is allowed again", func() {
		now := metav1.Now()
		bmc.DeletionTimestamp = &now
		bmc.Finalizers = []string{constants.BMCFinalizer}
		updated := bmc.DeepCopy()
		updated.Finalizers = nil

		expectConfig("allowedNamespaces: [drivers]")
		_, err := validator.ValidateUpdate(ctx, bmc, updated)
		Expect(err).To(MatchError(ContainSubstring("allowedNamespaces")))

		expectConfig("allowedNamespaces: [hardware]")
		_, err = validator.ValidateUpdate(ctx, bmc, updated)
		Expect(err).NotTo(HaveOccurred())
	})
})
