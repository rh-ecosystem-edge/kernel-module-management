package admissionpolicy

import (
	"context"
	"errors"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	admissionv1 "k8s.io/api/admissionregistration/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/manager"
)

func TestAdmissionPolicy(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "KMM admission policy")
}

type testManager struct {
	manager.Manager
	mapper   meta.RESTMapper
	client   client.Client
	recorder *record.FakeRecorder
	runnable manager.Runnable
}

func (m *testManager) GetRESTMapper() meta.RESTMapper                  { return m.mapper }
func (m *testManager) GetAPIReader() client.Reader                     { return m.client }
func (m *testManager) GetClient() client.Client                        { return m.client }
func (m *testManager) GetEventRecorderFor(string) record.EventRecorder { return m.recorder }
func (m *testManager) Add(r manager.Runnable) error {
	m.runnable = r
	return nil
}

type failingMapper struct{ meta.RESTMapper }

func (failingMapper) RESTMapping(schema.GroupKind, ...string) (*meta.RESTMapping, error) {
	return nil, errors.New("discovery failed")
}

var _ = Describe("Setup", func() {
	DescribeTable("warns and continues without installing the policy", func(kinds []string) {
		gv := admissionv1.SchemeGroupVersion
		mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{gv})
		for _, kind := range kinds {
			mapper.Add(gv.WithKind(kind), meta.RESTScopeRoot)
		}
		mgr := &testManager{mapper: mapper, recorder: record.NewFakeRecorder(1)}
		Expect(Setup(context.Background(), mgr, "openshift-kmm")).To(Succeed())
		Expect(mgr.runnable).NotTo(BeNil())
		Expect(mgr.recorder.Events).To(Receive(HavePrefix("Warning ValidatingAdmissionPolicyUnavailable Skipping kmm-resource-access")))
	},
		Entry("when both APIs are missing", []string{}),
		Entry("when only the policy API is served", []string{"ValidatingAdmissionPolicy"}),
		Entry("when only the binding API is served", []string{"ValidatingAdmissionPolicyBinding"}),
	)

	It("reports discovery errors", func() {
		mgr := &testManager{mapper: failingMapper{}, recorder: record.NewFakeRecorder(1)}
		Expect(Setup(context.Background(), mgr, "openshift-kmm")).To(MatchError(ContainSubstring("discovery failed")))
		Expect(mgr.runnable).To(BeNil())
		Expect(mgr.recorder.Events).NotTo(Receive())
	})
})

var _ = Describe("ensurePolicy", func() {
	ctx := context.Background()
	key := client.ObjectKey{Name: "kmm-resource-access"}
	var (
		cl     client.Client
		writes []string
	)

	BeforeEach(func() {
		writes = nil
		cl = fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
			Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, p client.Patch, opts ...client.PatchOption) error {
				Expect(obj.GetName()).To(Equal(key.Name))
				Expect(obj.GetNamespace()).To(BeEmpty())
				Expect(obj.GetLabels()).To(HaveKeyWithValue("app.kubernetes.io/managed-by", "kmm-operator"))
				Expect((&client.PatchOptions{}).ApplyOptions(opts).FieldManager).To(Equal("kmm-operator"))
				writes = append(writes, obj.GetObjectKind().GroupVersionKind().Kind)
				if p.Type() == types.ApplyPatchType {
					// The fake client does not implement server-side apply.
					Expect(obj.GetResourceVersion()).To(BeEmpty())
					return c.Create(ctx, obj)
				}
				return c.Patch(ctx, obj, p, opts...)
			},
		}).Build()
	})

	It("warns once, then installs the policy and binding when the APIs become available", func() {
		gv := admissionv1.SchemeGroupVersion
		mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{gv})
		mgr := &testManager{mapper: mapper, client: cl, recorder: record.NewFakeRecorder(2)}
		r := &reconciler{mgr: mgr, operatorNamespace: "openshift-kmm"}
		Expect(r.reconcile(ctx)).To(Succeed())
		Expect(mgr.recorder.Events).To(Receive())
		Expect(r.reconcile(ctx)).To(Succeed())
		Expect(mgr.recorder.Events).NotTo(Receive())
		Expect(writes).To(BeEmpty())
		mapper.Add(gv.WithKind("ValidatingAdmissionPolicy"), meta.RESTScopeRoot)
		mapper.Add(gv.WithKind("ValidatingAdmissionPolicyBinding"), meta.RESTScopeRoot)
		Expect(r.reconcile(ctx)).To(Succeed())
		Expect(r.reconcile(ctx)).To(Succeed())
		Expect(mgr.recorder.Events).NotTo(Receive())
		Expect(writes).To(Equal([]string{"ValidatingAdmissionPolicy", "ValidatingAdmissionPolicyBinding"}))

		var policy admissionv1.ValidatingAdmissionPolicy
		Expect(cl.Get(ctx, key, &policy)).To(Succeed())
		Expect(*policy.Spec.FailurePolicy).To(Equal(admissionv1.Fail))
		Expect(policy.Spec.MatchConstraints.ResourceRules).To(HaveLen(1))
		rule := policy.Spec.MatchConstraints.ResourceRules[0]
		Expect(rule.APIGroups).To(Equal([]string{"kmm.sigs.x-k8s.io"}))
		Expect(rule.APIVersions).To(Equal([]string{"*"}))
		Expect(rule.Resources).To(ConsistOf("modules", "bootmoduleconfigs"))
		Expect(rule.Operations).To(ConsistOf(admissionv1.Create, admissionv1.Update))
		Expect(*rule.Scope).To(Equal(admissionv1.NamespacedScope))
		Expect(policy.Spec.Validations).To(HaveLen(2))
		for i, resource := range []string{"modules", "bootmoduleconfigs"} {
			v := policy.Spec.Validations[i]
			Expect(*v.Reason).To(Equal(metav1.StatusReasonForbidden))
			Expect(v.Expression).To(Equal("request.resource.resource != '" + resource + "' || authorizer.group('').resource('namespaces').name(request.namespace).check('manage-kmm-" + resource + "').allowed()"))
		}

		var binding admissionv1.ValidatingAdmissionPolicyBinding
		Expect(cl.Get(ctx, key, &binding)).To(Succeed())
		Expect(binding.Spec.PolicyName).To(Equal(key.Name))
		Expect(binding.Spec.ValidationActions).To(ConsistOf(admissionv1.Deny, admissionv1.Audit))
		Expect(cl.Delete(ctx, &binding)).To(Succeed())
		Expect(ensurePolicy(ctx, cl, cl)).To(Succeed())
		Expect(cl.Get(ctx, key, &binding)).To(Succeed())
	})

	It("adopts customer objects in place and restores coverage of all namespaces", func() {
		policy := &admissionv1.ValidatingAdmissionPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, UID: "original-policy", Labels: map[string]string{"team": "platform"}},
			Spec: admissionv1.ValidatingAdmissionPolicySpec{
				MatchConditions: []admissionv1.MatchCondition{{Name: "disabled", Expression: "false"}},
			},
		}
		binding := &admissionv1.ValidatingAdmissionPolicyBinding{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, UID: "original-binding", Annotations: map[string]string{"note": "keep"}},
			Spec: admissionv1.ValidatingAdmissionPolicyBindingSpec{
				PolicyName:        key.Name,
				MatchResources:    &admissionv1.MatchResources{NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"team": "one"}}},
				ValidationActions: []admissionv1.ValidationAction{admissionv1.Warn, admissionv1.Audit},
			},
		}
		Expect(cl.Create(ctx, policy)).To(Succeed())
		Expect(cl.Create(ctx, binding)).To(Succeed())
		Expect(ensurePolicy(ctx, cl, cl)).To(Succeed())
		Expect(cl.Get(ctx, key, policy)).To(Succeed())
		Expect(policy.UID).To(Equal(types.UID("original-policy")))
		Expect(policy.Labels).To(HaveKeyWithValue("team", "platform"))
		Expect(policy.Spec.MatchConditions).To(BeEmpty())
		Expect(policy.Spec.Validations).To(HaveLen(2))
		Expect(cl.Get(ctx, key, binding)).To(Succeed())
		Expect(binding.UID).To(Equal(types.UID("original-binding")))
		Expect(binding.Annotations).To(HaveKeyWithValue("note", "keep"))
		Expect(binding.Spec.MatchResources).To(BeNil())
		Expect(binding.Spec.ValidationActions).To(ConsistOf(admissionv1.Deny, admissionv1.Audit))
	})

	It("propagates read errors without trying to create either object", func() {
		reader := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
			Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
				return errors.New("read failed")
			},
		}).Build()
		Expect(ensurePolicy(ctx, reader, cl)).To(MatchError(ContainSubstring("read failed")))
		Expect(writes).To(BeEmpty())
	})

	It("does not bind a policy that failed to install", func() {
		writer := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
			Patch: func(_ context.Context, _ client.WithWatch, obj client.Object, _ client.Patch, _ ...client.PatchOption) error {
				Expect(obj).To(BeAssignableToTypeOf(&admissionv1.ValidatingAdmissionPolicy{}))
				return errors.New("write failed")
			},
		}).Build()
		Expect(ensurePolicy(ctx, cl, writer)).To(MatchError(ContainSubstring("write failed")))
	})
})
