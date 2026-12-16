package webhook

import (
	"net/http"
	"net/http/httptest"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	kmmv1beta1 "github.com/rh-ecosystem-edge/kernel-module-management/api/v1beta1"
	"github.com/rh-ecosystem-edge/kernel-module-management/internal/client"
	"go.uber.org/mock/gomock"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
)

type allowlistTestManager struct {
	ctrl.Manager
	reader ctrlclient.Reader
	scheme *runtime.Scheme
	server webhook.Server
}

func (m *allowlistTestManager) GetAPIReader() ctrlclient.Reader  { return m.reader }
func (m *allowlistTestManager) GetConfig() *rest.Config          { return &rest.Config{} }
func (m *allowlistTestManager) GetScheme() *runtime.Scheme       { return m.scheme }
func (m *allowlistTestManager) GetWebhookServer() webhook.Server { return m.server }

var _ = Describe("newNamespaceAllowlist", func() {
	It("registers both routes with the direct API reader and the same operator ConfigMap", func() {
		mgr := &allowlistTestManager{
			reader: client.NewMockClient(gomock.NewController(GinkgoT())),
			scheme: runtime.NewScheme(),
			server: webhook.NewServer(webhook.Options{}),
		}
		Expect(kmmv1beta1.AddToScheme(mgr.scheme)).To(Succeed())
		key := types.NamespacedName{Namespace: "openshift-kmm", Name: "custom-kmm-config"}
		mod := NewModuleValidator(GinkgoLogr, nil, nil)
		bmc := &BootModuleConfigValidator{}
		Expect(mod.SetupWebhookWithManager(mgr, key)).To(Succeed())
		Expect(bmc.SetupWebhookWithManager(mgr, key)).To(Succeed())

		for kind, check := range map[string]namespaceAllowlist{
			"module":           mod.namespaceAllowlist,
			"bootmoduleconfig": bmc.namespaceAllowlist,
		} {
			path := "/validate-kmm-sigs-x-k8s-io-v1beta1-" + kind
			_, route := mgr.server.WebhookMux().Handler(httptest.NewRequest(http.MethodPost, path, nil))
			Expect(route).To(Equal(path))
			Expect(check.configReader).To(BeIdenticalTo(mgr.reader))
			Expect(check.configMap).To(Equal(key))
		}
	})
})
