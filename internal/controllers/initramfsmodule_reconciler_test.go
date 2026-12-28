package controllers

import (
	"context"
	"errors"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	imagev1 "github.com/openshift/api/image/v1"
	mcfgv1 "github.com/openshift/api/machineconfiguration/v1"
	kmmv1beta1 "github.com/rh-ecosystem-edge/kernel-module-management/api/v1beta1"
	kmmclient "github.com/rh-ecosystem-edge/kernel-module-management/internal/client"
	"github.com/rh-ecosystem-edge/kernel-module-management/internal/constants"
	"github.com/rh-ecosystem-edge/kernel-module-management/internal/filter"
	"github.com/rh-ecosystem-edge/kernel-module-management/internal/mcfg"
	"github.com/rh-ecosystem-edge/kernel-module-management/internal/mic"
	"github.com/rh-ecosystem-edge/kernel-module-management/internal/node"
	"github.com/rh-ecosystem-edge/kernel-module-management/internal/syncronizedmap"
	"github.com/rh-ecosystem-edge/kernel-module-management/internal/utils"
	"go.uber.org/mock/gomock"
	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/workqueue"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const (
	irmName     = "nic"
	irmNS       = "ns"
	imageRepo   = "registry.example.com/kmods/nic:v1"
	osImageRepo = "image-registry.openshift-image-registry.svc:5000/openshift-machine-config-operator/kmm-initramfs:"
)

var (
	workerSelector     = map[string]string{"node-role.kubernetes.io/worker": ""}
	initramfsRoleLabel = map[string]string{mcfg.InitramfsNodeRoleLabel: ""}
)

func nodeWithKernel(name, kernel string) v1.Node {
	return v1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Status:     v1.NodeStatus{NodeInfo: v1.NodeSystemInfo{KernelVersion: kernel}},
	}
}

func newIRM(selector map[string]string, build *kmmv1beta1.Build, sign *kmmv1beta1.Sign) *kmmv1beta1.InitramfsModule {
	return &kmmv1beta1.InitramfsModule{
		ObjectMeta: metav1.ObjectMeta{Name: irmName, Namespace: irmNS},
		Spec: kmmv1beta1.InitramfsModuleSpec{
			Selector:        selector,
			ModuleNames:     []string{"nic"},
			ContainerImage:  imageRepo,
			Build:           build,
			Sign:            sign,
			DirName:         "/opt/modules",
			ImageRepoSecret: &v1.LocalObjectReference{Name: "pull-secret"},
		},
	}
}

func imageSpec(kernel string, build *kmmv1beta1.Build, sign *kmmv1beta1.Sign, irm *kmmv1beta1.InitramfsModule) kmmv1beta1.ModuleImageSpec {
	return kmmv1beta1.ModuleImageSpec{
		Image:         imageRepo + "-" + kernel,
		KernelVersion: kernel,
		Build:         build,
		Sign:          sign,
		DirName:       irm.Spec.DirName,
	}
}

var _ = Describe("InitramfsModuleReconciler_Reconcile", func() {
	const targetKernel = "6.2.0"
	var (
		ctrl       *gomock.Controller
		mockHelper *MockinitramfsModuleReconcilerHelper
		r          *initramfsModuleReconciler
		ctx        context.Context
	)

	BeforeEach(func() {
		ctrl = gomock.NewController(GinkgoT())
		mockHelper = NewMockinitramfsModuleReconcilerHelper(ctrl)
		r = &initramfsModuleReconciler{helper: mockHelper, dtkTag: "latest-rhel-10"}
		ctx = context.Background()
	})

	It("calls only finalize when the CR is deleting", func() {
		irm := newIRM(nil, nil, nil)
		now := metav1.Now()
		irm.DeletionTimestamp = &now
		mockHelper.EXPECT().finalize(ctx, irm).Return(nil)

		res, err := r.Reconcile(ctx, irm)

		Expect(err).NotTo(HaveOccurred())
		Expect(res).To(Equal(reconcile.Result{}))
	})

	It("returns the finalize error", func() {
		irm := newIRM(nil, nil, nil)
		now := metav1.Now()
		irm.DeletionTimestamp = &now
		mockHelper.EXPECT().finalize(ctx, irm).Return(errors.New("finalize failed"))

		_, err := r.Reconcile(ctx, irm)

		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("finalize failed"))
	})

	It("returns the finalizer error and does not reconcile further", func() {
		irm := newIRM(nil, nil, nil)
		mockHelper.EXPECT().handleFinalizer(ctx, irm).Return(errors.New("patch failed"))

		_, err := r.Reconcile(ctx, irm)

		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("patch failed"))
	})

	It("requeues every 20 seconds while the target kernel is unknown", func() {
		irm := newIRM(nil, nil, nil)
		retry := reconcile.Result{RequeueAfter: 20 * time.Second}
		mockHelper.EXPECT().handleFinalizer(ctx, irm).Return(nil).Times(2)
		mockHelper.EXPECT().resolveTargetKernel(ctx, r.dtkTag).Return("", nil).Times(2)

		for range 2 {
			result, err := r.Reconcile(ctx, irm)

			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(retry))
		}
	})

	It("returns the target kernel selection error before writing any resources", func() {
		irm := newIRM(nil, nil, nil)
		failure := errors.New("could not resolve a kernel")
		mockHelper.EXPECT().handleFinalizer(ctx, irm).Return(nil)
		mockHelper.EXPECT().resolveTargetKernel(ctx, r.dtkTag).Return("", failure)

		_, err := r.Reconcile(ctx, irm)

		Expect(err).To(MatchError(failure))
	})

	It("returns the list error and does not build images", func() {
		irm := newIRM(nil, nil, nil)
		mockHelper.EXPECT().handleFinalizer(ctx, irm).Return(nil)
		mockHelper.EXPECT().resolveTargetKernel(ctx, r.dtkTag).Return(targetKernel, nil)
		mockHelper.EXPECT().listSelectedNodes(ctx, irm).Return(nil, errors.New("list failed"))

		_, err := r.Reconcile(ctx, irm)

		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("list failed"))
	})

	It("returns the node label error and does not build images", func() {
		irm := newIRM(nil, nil, nil)
		nodes := []v1.Node{nodeWithKernel("n1", "6.1.0")}
		mockHelper.EXPECT().handleFinalizer(ctx, irm).Return(nil)
		mockHelper.EXPECT().resolveTargetKernel(ctx, r.dtkTag).Return(targetKernel, nil)
		mockHelper.EXPECT().listSelectedNodes(ctx, irm).Return(nodes, nil)
		mockHelper.EXPECT().handleNodeLabels(ctx, irm, nodes).Return(errors.New("label failed"))

		_, err := r.Reconcile(ctx, irm)

		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("label failed"))
	})

	It("passes the target kernel and secret names to MachineOSConfig after the pool update", func() {
		irm := newIRM(nil, nil, nil)
		nodes := []v1.Node{nodeWithKernel("n1", "6.1.0")}
		gomock.InOrder(
			mockHelper.EXPECT().handleFinalizer(ctx, irm).Return(nil),
			mockHelper.EXPECT().resolveTargetKernel(ctx, r.dtkTag).Return(targetKernel, nil),
			mockHelper.EXPECT().listSelectedNodes(ctx, irm).Return(nodes, nil),
			mockHelper.EXPECT().handleNodeLabels(ctx, irm, nodes).Return(nil),
			mockHelper.EXPECT().handleReadyLabels(ctx, irm, nodes).Return(nil),
			mockHelper.EXPECT().handleMIC(ctx, irm, targetKernel).Return(nil),
			mockHelper.EXPECT().isKmodImageReady(ctx, irm, targetKernel).Return(true, nil),
			mockHelper.EXPECT().handleMachineConfigPool(ctx, irm).Return(nil),
			mockHelper.EXPECT().handleMachineOSConfigSecrets(ctx, irm).Return(mcfg.InitramfsPullSecretName, "builder-dockercfg-mco", nil),
			mockHelper.EXPECT().handleMachineOSConfig(ctx, irm, targetKernel, mcfg.InitramfsPullSecretName, "builder-dockercfg-mco").Return(nil),
		)

		res, err := r.Reconcile(ctx, irm)

		Expect(err).NotTo(HaveOccurred())
		Expect(res).To(Equal(reconcile.Result{}))
	})

	It("returns the handleMIC error", func() {
		irm := newIRM(nil, nil, nil)
		nodes := []v1.Node{nodeWithKernel("n1", "6.1.0")}
		mockHelper.EXPECT().handleFinalizer(ctx, irm).Return(nil)
		mockHelper.EXPECT().resolveTargetKernel(ctx, r.dtkTag).Return(targetKernel, nil)
		mockHelper.EXPECT().listSelectedNodes(ctx, irm).Return(nodes, nil)
		mockHelper.EXPECT().handleNodeLabels(ctx, irm, nodes).Return(nil)
		mockHelper.EXPECT().handleReadyLabels(ctx, irm, nodes).Return(nil)
		mockHelper.EXPECT().handleMIC(ctx, irm, targetKernel).Return(errors.New("apply failed"))

		_, err := r.Reconcile(ctx, irm)

		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("apply failed"))
	})

	It("does not create the pool or MachineOSConfig when the image does not exist yet", func() {
		irm := newIRM(nil, nil, nil)
		nodes := []v1.Node{nodeWithKernel("n1", "6.1.0")}
		gomock.InOrder(
			mockHelper.EXPECT().handleFinalizer(ctx, irm).Return(nil),
			mockHelper.EXPECT().resolveTargetKernel(ctx, r.dtkTag).Return(targetKernel, nil),
			mockHelper.EXPECT().listSelectedNodes(ctx, irm).Return(nodes, nil),
			mockHelper.EXPECT().handleNodeLabels(ctx, irm, nodes).Return(nil),
			mockHelper.EXPECT().handleReadyLabels(ctx, irm, nodes).Return(nil),
			mockHelper.EXPECT().handleMIC(ctx, irm, targetKernel).Return(nil),
			mockHelper.EXPECT().isKmodImageReady(ctx, irm, targetKernel).Return(false, nil),
		)

		res, err := r.Reconcile(ctx, irm)

		Expect(err).NotTo(HaveOccurred())
		Expect(res).To(Equal(reconcile.Result{}))
	})

	It("returns the image status error and does not create the pool", func() {
		irm := newIRM(nil, nil, nil)
		nodes := []v1.Node{nodeWithKernel("n1", "6.1.0")}
		gomock.InOrder(
			mockHelper.EXPECT().handleFinalizer(ctx, irm).Return(nil),
			mockHelper.EXPECT().resolveTargetKernel(ctx, r.dtkTag).Return(targetKernel, nil),
			mockHelper.EXPECT().listSelectedNodes(ctx, irm).Return(nodes, nil),
			mockHelper.EXPECT().handleNodeLabels(ctx, irm, nodes).Return(nil),
			mockHelper.EXPECT().handleReadyLabels(ctx, irm, nodes).Return(nil),
			mockHelper.EXPECT().handleMIC(ctx, irm, targetKernel).Return(nil),
			mockHelper.EXPECT().isKmodImageReady(ctx, irm, targetKernel).Return(false, errors.New("get failed")),
		)

		_, err := r.Reconcile(ctx, irm)

		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("get failed"))
	})

	It("keeps reconciling when the ready-label update fails and returns the error at the end", func() {
		irm := newIRM(nil, nil, nil)
		nodes := []v1.Node{nodeWithKernel("n1", "6.1.0")}
		readyLabelFailure := errors.New("label patch failed")
		gomock.InOrder(
			mockHelper.EXPECT().handleFinalizer(ctx, irm).Return(nil),
			mockHelper.EXPECT().resolveTargetKernel(ctx, r.dtkTag).Return(targetKernel, nil),
			mockHelper.EXPECT().listSelectedNodes(ctx, irm).Return(nodes, nil),
			mockHelper.EXPECT().handleNodeLabels(ctx, irm, nodes).Return(nil),
			mockHelper.EXPECT().handleReadyLabels(ctx, irm, nodes).Return(readyLabelFailure),
			mockHelper.EXPECT().handleMIC(ctx, irm, targetKernel).Return(nil),
			mockHelper.EXPECT().isKmodImageReady(ctx, irm, targetKernel).Return(true, nil),
			mockHelper.EXPECT().handleMachineConfigPool(ctx, irm).Return(nil),
			mockHelper.EXPECT().handleMachineOSConfigSecrets(ctx, irm).Return(mcfg.InitramfsPullSecretName, "builder-dockercfg-mco", nil),
			mockHelper.EXPECT().handleMachineOSConfig(ctx, irm, targetKernel, mcfg.InitramfsPullSecretName, "builder-dockercfg-mco").Return(nil),
		)

		_, err := r.Reconcile(ctx, irm)

		Expect(err).To(MatchError(readyLabelFailure))
	})

	It("still returns the ready-label error when the image is not ready", func() {
		irm := newIRM(nil, nil, nil)
		nodes := []v1.Node{nodeWithKernel("n1", "6.1.0")}
		readyLabelFailure := errors.New("label patch failed")
		gomock.InOrder(
			mockHelper.EXPECT().handleFinalizer(ctx, irm).Return(nil),
			mockHelper.EXPECT().resolveTargetKernel(ctx, r.dtkTag).Return(targetKernel, nil),
			mockHelper.EXPECT().listSelectedNodes(ctx, irm).Return(nodes, nil),
			mockHelper.EXPECT().handleNodeLabels(ctx, irm, nodes).Return(nil),
			mockHelper.EXPECT().handleReadyLabels(ctx, irm, nodes).Return(readyLabelFailure),
			mockHelper.EXPECT().handleMIC(ctx, irm, targetKernel).Return(nil),
			mockHelper.EXPECT().isKmodImageReady(ctx, irm, targetKernel).Return(false, nil),
		)

		_, err := r.Reconcile(ctx, irm)

		Expect(err).To(MatchError(readyLabelFailure))
	})

	It("returns the MachineConfigPool error", func() {
		irm := newIRM(nil, nil, nil)
		nodes := []v1.Node{nodeWithKernel("n1", "6.1.0")}
		mockHelper.EXPECT().handleFinalizer(ctx, irm).Return(nil)
		mockHelper.EXPECT().resolveTargetKernel(ctx, r.dtkTag).Return(targetKernel, nil)
		mockHelper.EXPECT().listSelectedNodes(ctx, irm).Return(nodes, nil)
		mockHelper.EXPECT().handleNodeLabels(ctx, irm, nodes).Return(nil)
		mockHelper.EXPECT().handleReadyLabels(ctx, irm, nodes).Return(nil)
		mockHelper.EXPECT().handleMIC(ctx, irm, targetKernel).Return(nil)
		mockHelper.EXPECT().isKmodImageReady(ctx, irm, targetKernel).Return(true, nil)
		mockHelper.EXPECT().handleMachineConfigPool(ctx, irm).Return(errors.New("mcp failed"))

		_, err := r.Reconcile(ctx, irm)

		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("mcp failed"))
	})

	It("returns the MachineOSConfig error", func() {
		irm := newIRM(nil, nil, nil)
		nodes := []v1.Node{nodeWithKernel("n1", "6.1.0")}
		mockHelper.EXPECT().handleFinalizer(ctx, irm).Return(nil)
		mockHelper.EXPECT().resolveTargetKernel(ctx, r.dtkTag).Return(targetKernel, nil)
		mockHelper.EXPECT().listSelectedNodes(ctx, irm).Return(nodes, nil)
		mockHelper.EXPECT().handleNodeLabels(ctx, irm, nodes).Return(nil)
		mockHelper.EXPECT().handleReadyLabels(ctx, irm, nodes).Return(nil)
		mockHelper.EXPECT().handleMIC(ctx, irm, targetKernel).Return(nil)
		mockHelper.EXPECT().isKmodImageReady(ctx, irm, targetKernel).Return(true, nil)
		mockHelper.EXPECT().handleMachineConfigPool(ctx, irm).Return(nil)
		mockHelper.EXPECT().handleMachineOSConfigSecrets(ctx, irm).Return(mcfg.InitramfsPullSecretName, "builder-dockercfg-mco", nil)
		mockHelper.EXPECT().handleMachineOSConfig(ctx, irm, targetKernel, mcfg.InitramfsPullSecretName, "builder-dockercfg-mco").Return(errors.New("mc failed"))

		_, err := r.Reconcile(ctx, irm)

		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("mc failed"))
	})
})

var _ = Describe("InitramfsModule target kernel selection", func() {
	const (
		targetOS       = "411.86.202210072320-0"
		oldOS          = "411.86.202210072319-0"
		targetRef      = "quay.io/openshift/dtk@sha256:target"
		oldRef         = "quay.io/openshift/dtk@sha256:old"
		targetKernel   = "5.14.0-427.el9.x86_64"
		otherKernel    = "5.14.0-426.el9.x86_64"
		realtimeKernel = "5.14.0-427.13.1.rt14.320.el9.x86_64+rt"
		arm64Kernel    = "5.14.0-427.el9.aarch64"
	)
	var (
		ctx       context.Context
		clnt      client.Client
		mapping   syncronizedmap.KernelOsDtkMapping
		helper    *initramfsModuleReconcilerHelperImpl
		streamKey = client.ObjectKey{Namespace: "openshift", Name: "driver-toolkit"}
	)

	importedTag := func(tag string, refs ...string) imagev1.NamedTagEventList {
		history := imagev1.NamedTagEventList{Tag: tag}
		for _, ref := range refs {
			history.Items = append(history.Items, imagev1.TagEvent{DockerImageReference: ref})
		}
		return history
	}
	createStream := func(tags ...imagev1.NamedTagEventList) {
		Expect(clnt.Create(ctx, &imagev1.ImageStream{
			ObjectMeta: metav1.ObjectMeta{Namespace: streamKey.Namespace, Name: streamKey.Name},
			Status:     imagev1.ImageStreamStatus{Tags: tags},
		})).To(Succeed())
	}
	createTargetStream := func() {
		createStream(importedTag("latest", targetRef), importedTag(targetOS, targetRef))
	}
	BeforeEach(func() {
		ctx = context.Background()
		scheme := runtime.NewScheme()
		Expect(imagev1.Install(scheme)).To(Succeed())
		clnt = fake.NewClientBuilder().WithScheme(scheme).Build()
		mapping = syncronizedmap.NewKernelOsDtkMapping()
		helper = &initramfsModuleReconcilerHelperImpl{
			client:             clnt,
			kernelOsDtkMapping: mapping,
		}
	})

	It("uses the current imported tags to select the target kernel", func() {
		createStream(importedTag("latest", targetRef, oldRef), importedTag(oldOS, oldRef, targetRef), importedTag(targetOS, targetRef))
		mapping.SetNodeInfo(targetKernel, targetOS)
		mapping.SetNodeInfo(otherKernel, oldOS)

		kernel, err := helper.resolveTargetKernel(ctx, "latest")

		Expect(err).NotTo(HaveOccurred())
		Expect(kernel).To(Equal(targetKernel))
	})

	It("does not fall back to latest when the selected RHEL 10 import is missing", func() {
		createTargetStream()
		mapping.SetNodeInfo(targetKernel, targetOS)

		kernel, err := helper.resolveTargetKernel(ctx, "latest-rhel-10")

		Expect(err).To(MatchError(ContainSubstring("latest-rhel-10")))
		Expect(kernel).To(BeEmpty())
	})

	DescribeTable("returns an error when the DTK image cannot identify a single target OS",
		func(tags []imagev1.NamedTagEventList) {
			createStream(tags...)
			kernel, err := helper.resolveTargetKernel(ctx, "latest")

			Expect(err).To(HaveOccurred())
			Expect(kernel).To(BeEmpty())
		},
		Entry("when latest is missing", []imagev1.NamedTagEventList{importedTag(targetOS, targetRef)}),
		Entry("when latest has no imports", []imagev1.NamedTagEventList{importedTag("latest"), importedTag(targetOS, targetRef)}),
		Entry("when latest has no current pull reference", []imagev1.NamedTagEventList{importedTag("latest", "", targetRef), importedTag(targetOS, targetRef)}),
		Entry("when an old import is the only matching pull reference", []imagev1.NamedTagEventList{importedTag("latest", targetRef), importedTag(targetOS, oldRef, targetRef)}),
		Entry("when the tag contains a suffix after the OS version", []imagev1.NamedTagEventList{importedTag("latest", targetRef), importedTag(targetOS+"-extra", targetRef)}),
		Entry("when multiple release tags point to the current image", []imagev1.NamedTagEventList{importedTag("latest", targetRef), importedTag(oldOS, targetRef), importedTag(targetOS, targetRef)}),
	)

	It("returns ImageStream read failures", func() {
		kernel, err := helper.resolveTargetKernel(ctx, "latest")

		Expect(apierrors.IsNotFound(err)).To(BeTrue(), "expected the ImageStream GET error to be preserved: %v", err)
		Expect(kernel).To(BeEmpty())
	})

	It("returns an empty result until an eligible default kernel is known", func() {
		createTargetStream()
		mapping.SetNodeInfo(otherKernel, oldOS)

		kernel, err := helper.resolveTargetKernel(ctx, "latest")
		Expect(err).NotTo(HaveOccurred())
		Expect(kernel).To(BeEmpty())

		mapping.SetNodeInfo("", targetOS)
		mapping.SetNodeInfo(realtimeKernel, targetOS)
		mapping.SetNodeInfo(arm64Kernel, targetOS)
		mapping.SetNodeInfo(arm64Kernel+"+64k", targetOS)
		kernel, err = helper.resolveTargetKernel(ctx, "latest")
		Expect(err).NotTo(HaveOccurred())
		Expect(kernel).To(BeEmpty())

		mapping.SetNodeInfo(targetKernel, targetOS)
		kernel, err = helper.resolveTargetKernel(ctx, "latest")
		Expect(err).NotTo(HaveOccurred())
		Expect(kernel).To(Equal(targetKernel))
	})

	It("selects the default kernel when realtime and ARM64 kernels share the target OS", func() {
		createTargetStream()
		mapping.SetNodeInfo(targetKernel, targetOS)
		mapping.SetNodeInfo(realtimeKernel, targetOS)
		mapping.SetNodeInfo(arm64Kernel, targetOS)
		mapping.SetNodeInfo(arm64Kernel+"+64k", targetOS)

		kernel, err := helper.resolveTargetKernel(ctx, "latest")
		Expect(err).NotTo(HaveOccurred())
		Expect(kernel).To(Equal(targetKernel))
	})

	It("returns an error when multiple default kernels match the target OS", func() {
		createTargetStream()
		mapping.SetNodeInfo(targetKernel, targetOS)
		mapping.SetNodeInfo(otherKernel, targetOS)

		kernel, err := helper.resolveTargetKernel(ctx, "latest")
		Expect(err).To(MatchError(ContainSubstring("multiple default kernels match RHCOS " + targetOS)))
		Expect(kernel).To(BeEmpty())
	})
})

var _ = Describe("initramfsModuleReconcilerHelper", func() {
	var (
		ctrl     *gomock.Controller
		mockNode *node.MockNode
		mockMIC  *mic.MockMIC
		h        initramfsModuleReconcilerHelper
		ctx      context.Context
	)

	BeforeEach(func() {
		ctrl = gomock.NewController(GinkgoT())
		mockNode = node.NewMockNode(ctrl)
		mockMIC = mic.NewMockMIC(ctrl)
		h = newInitramfsModuleReconcilerHelper(nil, mockMIC, mockNode, nil, nil)
		ctx = context.Background()
	})

	expectPatch := func(irm *kmmv1beta1.InitramfsModule, images []kmmv1beta1.ModuleImageSpec, ret error) {
		mockMIC.EXPECT().CreateOrPatch(
			ctx, "irm-"+irmName, irmNS, images, irm.Spec.ImageRepoSecret,
			v1.PullPolicy(""), true, nil, nil, irm,
		).Return(ret)
	}

	It("lists worker nodes when the selector is nil", func() {
		mockNode.EXPECT().GetAllNodesBySelector(ctx, workerSelector).Return([]v1.Node{}, nil)

		nodes, err := h.listSelectedNodes(ctx, newIRM(nil, nil, nil))

		Expect(err).NotTo(HaveOccurred())
		Expect(nodes).To(BeEmpty())
	})

	It("lists worker nodes when the selector is empty", func() {
		mockNode.EXPECT().GetAllNodesBySelector(ctx, workerSelector).Return([]v1.Node{}, nil)

		nodes, err := h.listSelectedNodes(ctx, newIRM(map[string]string{}, nil, nil))

		Expect(err).NotTo(HaveOccurred())
		Expect(nodes).To(BeEmpty())
	})

	It("passes a custom selector through", func() {
		selector := map[string]string{"kmm-test": "initramfs"}
		mockNode.EXPECT().GetAllNodesBySelector(ctx, selector).Return(nil, errors.New("list failed"))

		_, err := h.listSelectedNodes(ctx, newIRM(selector, nil, nil))

		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("list failed"))
	})

	It("requests one image with a tag-safe suffix and the original kernel build input", func() {
		build := &kmmv1beta1.Build{
			DockerfileConfigMap: &v1.LocalObjectReference{Name: "dockerfile"},
		}
		sign := &kmmv1beta1.Sign{
			KeySecret:  &v1.LocalObjectReference{Name: "key"},
			CertSecret: &v1.LocalObjectReference{Name: "cert"},
		}
		irm := newIRM(nil, build, sign)
		spec := imageSpec("6.1.0+rt+test", build, sign, irm)
		spec.Image = imageRepo + "-6.1.0-rt-test"
		expectPatch(irm, []kmmv1beta1.ModuleImageSpec{spec}, nil)

		Expect(h.handleMIC(ctx, irm, "6.1.0+rt+test")).To(Succeed())
	})

	It("returns the CreateOrPatch error", func() {
		irm := newIRM(nil, nil, nil)
		failure := errors.New("apply failed")
		expectPatch(irm, []kmmv1beta1.ModuleImageSpec{imageSpec("6.1.0", nil, nil, irm)}, failure)

		Expect(h.handleMIC(ctx, irm, "6.1.0")).To(MatchError(failure))
	})

	It("finalizes without labels to remove", func() {
		mockNode.EXPECT().GetAllNodesBySelector(ctx, nil).Return(nil, nil)
		Expect(h.finalize(ctx, newIRM(nil, nil, nil))).To(Succeed())
	})

	It("removes the ready label from every node and drops the finalizer", func() {
		scheme := runtime.NewScheme()
		Expect(kmmv1beta1.AddToScheme(scheme)).To(Succeed())
		Expect(mcfgv1.Install(scheme)).To(Succeed())

		irm := newIRM(nil, nil, nil)
		irm.Finalizers = []string{constants.InitramfsModuleFinalizer}
		clnt := fake.NewClientBuilder().WithScheme(scheme).WithObjects(irm).Build()

		readyLabel := utils.GetInitramfsModuleReadyNodeLabel(irm.Namespace, irm.Name)
		nodeAPI := node.NewMockNode(ctrl)
		helper := newInitramfsModuleReconcilerHelper(clnt, nil, nodeAPI, nil, nil)
		irmInMemory := irm.DeepCopy()

		allNodes := []v1.Node{
			{ObjectMeta: metav1.ObjectMeta{Name: "n1", Labels: map[string]string{readyLabel: ""}}},
			{ObjectMeta: metav1.ObjectMeta{Name: "n2", Labels: map[string]string{readyLabel: ""}}},
		}

		gomock.InOrder(
			nodeAPI.EXPECT().GetAllNodesBySelector(ctx, nil).Return(allNodes, nil),
			nodeAPI.EXPECT().UpdateLabels(ctx, &allNodes[0], nil, map[string]string{readyLabel: "", mcfg.InitramfsNodeRoleLabel: ""}).Return(nil),
			nodeAPI.EXPECT().UpdateLabels(ctx, &allNodes[1], nil, map[string]string{readyLabel: "", mcfg.InitramfsNodeRoleLabel: ""}).Return(nil),
		)

		Expect(helper.finalize(ctx, irmInMemory)).To(Succeed())

		updated := &kmmv1beta1.InitramfsModule{}
		Expect(clnt.Get(ctx, client.ObjectKeyFromObject(irm), updated)).To(Succeed())
		Expect(updated.Finalizers).NotTo(ContainElement(constants.InitramfsModuleFinalizer))
		Expect(irmInMemory.Finalizers).NotTo(ContainElement(constants.InitramfsModuleFinalizer))
	})

	It("deletes owned MachineOSConfig and MachineConfigPool before dropping the finalizer", func() {
		scheme := runtime.NewScheme()
		Expect(kmmv1beta1.AddToScheme(scheme)).To(Succeed())
		Expect(mcfgv1.Install(scheme)).To(Succeed())

		irm := newIRM(map[string]string{"kmm-test": "initramfs"}, nil, nil)
		irm.UID = types.UID("irm-uid")
		irm.Finalizers = []string{constants.InitramfsModuleFinalizer}
		stamp := map[string]string{
			mcfg.InitramfsModuleNamespaceAnnotation: irm.Namespace,
			mcfg.InitramfsModuleNameAnnotation:      irm.Name,
			mcfg.InitramfsModuleUIDAnnotation:       string(irm.UID),
		}
		mosc := &mcfgv1.MachineOSConfig{ObjectMeta: metav1.ObjectMeta{
			Name:        mcfg.InitramfsMachineOSConfigName,
			Annotations: stamp,
		}}
		pool := &mcfgv1.MachineConfigPool{ObjectMeta: metav1.ObjectMeta{
			Name:        mcfg.InitramfsPoolName,
			Annotations: stamp,
		}}
		clnt := fake.NewClientBuilder().WithScheme(scheme).WithObjects(irm, mosc, pool).Build()
		nodeAPI := node.NewMockNode(ctrl)
		helper := newInitramfsModuleReconcilerHelper(clnt, nil, nodeAPI, nil, nil)
		nodeAPI.EXPECT().GetAllNodesBySelector(ctx, nil).Return(nil, nil)

		Expect(helper.finalize(ctx, irm)).To(Succeed())
		moscErr := clnt.Get(ctx, client.ObjectKey{Name: mcfg.InitramfsMachineOSConfigName}, &mcfgv1.MachineOSConfig{})
		Expect(apierrors.IsNotFound(moscErr)).To(BeTrue())
		poolErr := clnt.Get(ctx, client.ObjectKey{Name: mcfg.InitramfsPoolName}, &mcfgv1.MachineConfigPool{})
		Expect(apierrors.IsNotFound(poolErr)).To(BeTrue())
		Expect(irm.Finalizers).NotTo(ContainElement(constants.InitramfsModuleFinalizer))
	})

	It("keeps shared resources and role labels while another InitramfsModule is active", func() {
		scheme := runtime.NewScheme()
		Expect(kmmv1beta1.AddToScheme(scheme)).To(Succeed())
		Expect(mcfgv1.Install(scheme)).To(Succeed())

		irm := newIRM(nil, nil, nil)
		irm.UID = types.UID("deleting-irm-uid")
		irm.Finalizers = []string{constants.InitramfsModuleFinalizer}
		now := metav1.Now()
		irm.DeletionTimestamp = &now

		sibling := newIRM(nil, nil, nil)
		sibling.Name = "storage"
		sibling.UID = types.UID("active-irm-uid")
		stamp := map[string]string{
			mcfg.InitramfsModuleNamespaceAnnotation: sibling.Namespace,
			mcfg.InitramfsModuleNameAnnotation:      sibling.Name,
			mcfg.InitramfsModuleUIDAnnotation:       string(sibling.UID),
		}
		mosc := &mcfgv1.MachineOSConfig{ObjectMeta: metav1.ObjectMeta{
			Name:        mcfg.InitramfsMachineOSConfigName,
			Annotations: stamp,
		}}
		pool := &mcfgv1.MachineConfigPool{ObjectMeta: metav1.ObjectMeta{
			Name:        mcfg.InitramfsPoolName,
			Annotations: stamp,
		}}
		irmStored := irm.DeepCopy()
		irmStored.DeletionTimestamp = nil
		clnt := fake.NewClientBuilder().WithScheme(scheme).WithObjects(irmStored, sibling, mosc, pool).Build()
		nodeAPI := node.NewMockNode(ctrl)
		helper := newInitramfsModuleReconcilerHelper(clnt, nil, nodeAPI, nil, nil)
		readyLabel := utils.GetInitramfsModuleReadyNodeLabel(irm.Namespace, irm.Name)
		nodes := []v1.Node{{ObjectMeta: metav1.ObjectMeta{
			Name: "worker-1",
			Labels: map[string]string{
				readyLabel:                  "",
				mcfg.InitramfsNodeRoleLabel: "",
			},
		}}}
		nodeAPI.EXPECT().GetAllNodesBySelector(ctx, nil).Return(nodes, nil)
		nodeAPI.EXPECT().UpdateLabels(ctx, &nodes[0], nil, map[string]string{readyLabel: ""}).Return(nil)

		Expect(helper.finalize(ctx, irm)).To(Succeed())
		Expect(clnt.Get(ctx, client.ObjectKey{Name: mcfg.InitramfsMachineOSConfigName}, &mcfgv1.MachineOSConfig{})).To(Succeed())
		Expect(clnt.Get(ctx, client.ObjectKey{Name: mcfg.InitramfsPoolName}, &mcfgv1.MachineConfigPool{})).To(Succeed())
		updated := &kmmv1beta1.InitramfsModule{}
		Expect(clnt.Get(ctx, client.ObjectKeyFromObject(irm), updated)).To(Succeed())
		Expect(updated.Finalizers).NotTo(ContainElement(constants.InitramfsModuleFinalizer))
	})

	It("does not wedge finalization when shared resources have a foreign stamp", func() {
		scheme := runtime.NewScheme()
		Expect(kmmv1beta1.AddToScheme(scheme)).To(Succeed())
		Expect(mcfgv1.Install(scheme)).To(Succeed())

		irm := newIRM(map[string]string{"kmm-test": "initramfs"}, nil, nil)
		irm.UID = types.UID("deleting-irm-uid")
		irm.Finalizers = []string{constants.InitramfsModuleFinalizer}
		stamp := map[string]string{
			mcfg.InitramfsModuleNamespaceAnnotation: "other-ns",
			mcfg.InitramfsModuleNameAnnotation:      "other-name",
			mcfg.InitramfsModuleUIDAnnotation:       "other-uid",
		}
		mosc := &mcfgv1.MachineOSConfig{ObjectMeta: metav1.ObjectMeta{
			Name:        mcfg.InitramfsMachineOSConfigName,
			Annotations: stamp,
		}}
		pool := &mcfgv1.MachineConfigPool{ObjectMeta: metav1.ObjectMeta{
			Name:        mcfg.InitramfsPoolName,
			Annotations: stamp,
		}}
		irmStored := irm.DeepCopy()
		irmStored.DeletionTimestamp = nil
		clnt := fake.NewClientBuilder().WithScheme(scheme).WithObjects(irmStored, mosc, pool).Build()
		nodeAPI := node.NewMockNode(ctrl)
		helper := newInitramfsModuleReconcilerHelper(clnt, nil, nodeAPI, nil, nil)
		nodeAPI.EXPECT().GetAllNodesBySelector(ctx, nil).Return(nil, nil)

		Expect(helper.finalize(ctx, irm)).To(Succeed())
		Expect(clnt.Get(ctx, client.ObjectKey{Name: mcfg.InitramfsMachineOSConfigName}, &mcfgv1.MachineOSConfig{})).To(Succeed())
		Expect(clnt.Get(ctx, client.ObjectKey{Name: mcfg.InitramfsPoolName}, &mcfgv1.MachineConfigPool{})).To(Succeed())
	})

})

var _ = Describe("kmod image readiness", func() {
	const kernelVersion = "6.1.0"

	var (
		clnt   *kmmclient.MockClient
		helper initramfsModuleReconcilerHelper
		ctx    context.Context
		irm    *kmmv1beta1.InitramfsModule
	)

	BeforeEach(func() {
		clnt = kmmclient.NewMockClient(gomock.NewController(GinkgoT()))
		helper = newInitramfsModuleReconcilerHelper(clnt, mic.New(clnt, nil), nil, nil, nil)
		ctx = context.Background()
		irm = newIRM(nil, nil, nil)
	})

	It("is not ready when the ModuleImagesConfig does not exist", func() {
		clnt.EXPECT().Get(ctx, client.ObjectKey{Name: "irm-" + irmName, Namespace: irmNS}, gomock.Any()).Return(notFound())

		ready, err := helper.isKmodImageReady(ctx, irm, kernelVersion)

		Expect(err).NotTo(HaveOccurred())
		Expect(ready).To(BeFalse())
	})

	It("returns the Get error", func() {
		failure := errors.New("get failed")
		clnt.EXPECT().Get(ctx, client.ObjectKey{Name: "irm-" + irmName, Namespace: irmNS}, gomock.Any()).Return(failure)

		ready, err := helper.isKmodImageReady(ctx, irm, kernelVersion)

		Expect(err).To(MatchError(failure))
		Expect(ready).To(BeFalse())
	})

	DescribeTable("checks the requested image in MIC status",
		func(status []kmmv1beta1.ModuleImageState, expectedReady bool) {
			micObj := existingInitramfsMIC()
			micObj.Status.ImagesStates = status
			expectGetMIC(clnt, ctx, micObj)

			ready, err := helper.isKmodImageReady(ctx, irm, kernelVersion)

			Expect(err).NotTo(HaveOccurred())
			Expect(ready).To(Equal(expectedReady))
		},
		Entry("with no reported image state", nil, false),
		Entry("when only the previous kernel image exists", []kmmv1beta1.ModuleImageState{
			{Image: imageRepo + "-6.0.0", Status: kmmv1beta1.ImageExists},
		}, false),
		Entry("when the requested image still needs building", []kmmv1beta1.ModuleImageState{
			{Image: imageRepo + "-" + kernelVersion, Status: kmmv1beta1.ImageNeedsBuilding},
		}, false),
		Entry("when the requested image exists and spec is empty", []kmmv1beta1.ModuleImageState{
			{Image: imageRepo + "-" + kernelVersion, Status: kmmv1beta1.ImageExists},
		}, true),
	)
})

var _ = Describe("handleNodeLabels", func() {
	var (
		ctrl     *gomock.Controller
		mockNode *node.MockNode
		h        initramfsModuleReconcilerHelper
		ctx      context.Context
	)

	BeforeEach(func() {
		ctrl = gomock.NewController(GinkgoT())
		mockNode = node.NewMockNode(ctrl)
		h = newInitramfsModuleReconcilerHelper(nil, nil, mockNode, nil, nil)
		ctx = context.Background()
	})

	It("adds the initramfs role label to worker nodes when the selector is empty", func() {
		irm := newIRM(nil, nil, nil)
		nodes := []v1.Node{
			nodeWithKernel("w1", "6.1.0"),
			nodeWithKernel("w2", "5.14.0"),
		}
		gomock.InOrder(
			mockNode.EXPECT().UpdateLabels(ctx, &nodes[0], initramfsRoleLabel, nil).Return(nil),
			mockNode.EXPECT().UpdateLabels(ctx, &nodes[1], initramfsRoleLabel, nil).Return(nil),
		)

		Expect(h.handleNodeLabels(ctx, irm, nodes)).To(Succeed())
	})

	It("adds the initramfs role label when the selector map is empty", func() {
		irm := newIRM(map[string]string{}, nil, nil)
		nodes := []v1.Node{nodeWithKernel("w1", "6.1.0")}
		mockNode.EXPECT().UpdateLabels(ctx, &nodes[0], initramfsRoleLabel, nil).Return(nil)

		Expect(h.handleNodeLabels(ctx, irm, nodes)).To(Succeed())
	})

	It("does not label nodes when the user set a selector", func() {
		irm := newIRM(map[string]string{"kmm-test": "initramfs"}, nil, nil)
		nodes := []v1.Node{nodeWithKernel("w1", "6.1.0")}

		Expect(h.handleNodeLabels(ctx, irm, nodes)).To(Succeed())
	})

	It("keeps labeling the remaining workers when one update fails", func() {
		irm := newIRM(nil, nil, nil)
		nodes := []v1.Node{
			nodeWithKernel("w1", "6.1.0"),
			nodeWithKernel("w2", "6.1.0"),
		}
		gomock.InOrder(
			mockNode.EXPECT().UpdateLabels(ctx, &nodes[0], initramfsRoleLabel, nil).Return(errors.New("conflict")),
			mockNode.EXPECT().UpdateLabels(ctx, &nodes[1], initramfsRoleLabel, nil).Return(nil),
		)

		err := h.handleNodeLabels(ctx, irm, nodes)

		Expect(err).To(MatchError(ContainSubstring("w1")))
		Expect(err.Error()).NotTo(ContainSubstring("w2"))
	})
})

var _ = Describe("handleReadyLabels", func() {
	It("labels selected nodes running a successful image and removes the label elsewhere", func() {
		ctx := context.Background()
		scheme := runtime.NewScheme()
		Expect(kmmv1beta1.AddToScheme(scheme)).To(Succeed())
		Expect(mcfgv1.Install(scheme)).To(Succeed())

		irm := newIRM(map[string]string{"kmm-test": "initramfs"}, nil, nil)
		irm.UID = types.UID("irm-uid")
		irm.Status.SuccessfulImagePullSpecs = []string{"registry.example.com/os@sha256:old"}
		mosc := &mcfgv1.MachineOSConfig{
			ObjectMeta: metav1.ObjectMeta{
				Name: mcfg.InitramfsMachineOSConfigName,
				Annotations: map[string]string{
					mcfg.InitramfsModuleNamespaceAnnotation: irm.Namespace,
					mcfg.InitramfsModuleNameAnnotation:      irm.Name,
					mcfg.InitramfsModuleUIDAnnotation:       string(irm.UID),
				},
			},
			Status: mcfgv1.MachineOSConfigStatus{CurrentImagePullSpec: "registry.example.com/os@sha256:new"},
		}
		clnt := fake.NewClientBuilder().WithScheme(scheme).WithObjects(irm, mosc).
			WithStatusSubresource(&kmmv1beta1.InitramfsModule{}).Build()
		ctrl := gomock.NewController(GinkgoT())
		mockNode := node.NewMockNode(ctrl)
		h := newInitramfsModuleReconcilerHelper(clnt, nil, mockNode, nil, nil)

		readyLabel := utils.GetInitramfsModuleReadyNodeLabel(irm.Namespace, irm.Name)
		selectedNodes := []v1.Node{nodeWithKernel("n1", "6.1.0"), nodeWithKernel("n2", "6.1.0")}
		allNodes := []v1.Node{
			{ObjectMeta: metav1.ObjectMeta{Name: "n1", Annotations: map[string]string{mcfg.MachineConfigCurrentImageAnnotation: "registry.example.com/os@sha256:new"}}},
			{ObjectMeta: metav1.ObjectMeta{Name: "n2", Annotations: map[string]string{mcfg.MachineConfigCurrentImageAnnotation: "registry.example.com/os@sha256:old"}}},
			{ObjectMeta: metav1.ObjectMeta{Name: "n3", Labels: map[string]string{readyLabel: ""}, Annotations: map[string]string{mcfg.MachineConfigCurrentImageAnnotation: "registry.example.com/os@sha256:new"}}},
		}
		gomock.InOrder(
			mockNode.EXPECT().GetAllNodesBySelector(ctx, nil).Return(allNodes, nil),
			mockNode.EXPECT().UpdateLabels(ctx, &allNodes[0], map[string]string{readyLabel: ""}, nil).Return(nil),
			mockNode.EXPECT().UpdateLabels(ctx, &allNodes[1], map[string]string{readyLabel: ""}, nil).Return(nil),
			mockNode.EXPECT().UpdateLabels(ctx, &allNodes[2], nil, map[string]string{readyLabel: ""}).Return(nil),
		)

		Expect(h.handleReadyLabels(ctx, irm, selectedNodes)).To(Succeed())
		Expect(irm.Status.SuccessfulImagePullSpecs).To(Equal([]string{
			"registry.example.com/os@sha256:old",
			"registry.example.com/os@sha256:new",
		}))
	})

	It("does not inherit the image from a MachineOSConfig owned by another InitramfsModule", func() {
		ctx := context.Background()
		scheme := runtime.NewScheme()
		Expect(kmmv1beta1.AddToScheme(scheme)).To(Succeed())
		Expect(mcfgv1.Install(scheme)).To(Succeed())

		irm := newIRM(map[string]string{"kmm-test": "initramfs"}, nil, nil)
		irm.UID = types.UID("new-irm-uid")
		mosc := &mcfgv1.MachineOSConfig{
			ObjectMeta: metav1.ObjectMeta{
				Name: mcfg.InitramfsMachineOSConfigName,
				Annotations: map[string]string{
					mcfg.InitramfsModuleNamespaceAnnotation: "old-ns",
					mcfg.InitramfsModuleNameAnnotation:      "old-name",
					mcfg.InitramfsModuleUIDAnnotation:       "old-irm-uid",
				},
			},
			Status: mcfgv1.MachineOSConfigStatus{CurrentImagePullSpec: "registry.example.com/os@sha256:old"},
		}
		clnt := fake.NewClientBuilder().WithScheme(scheme).WithObjects(irm, mosc).Build()
		ctrl := gomock.NewController(GinkgoT())
		mockNode := node.NewMockNode(ctrl)
		h := newInitramfsModuleReconcilerHelper(clnt, nil, mockNode, nil, nil)

		readyLabel := utils.GetInitramfsModuleReadyNodeLabel(irm.Namespace, irm.Name)
		selectedNodes := []v1.Node{nodeWithKernel("n1", "6.1.0")}
		allNodes := []v1.Node{{ObjectMeta: metav1.ObjectMeta{
			Name:        "n1",
			Labels:      map[string]string{readyLabel: ""},
			Annotations: map[string]string{mcfg.MachineConfigCurrentImageAnnotation: "registry.example.com/os@sha256:old"},
		}}}
		mockNode.EXPECT().GetAllNodesBySelector(ctx, nil).Return(allNodes, nil)
		mockNode.EXPECT().UpdateLabels(ctx, &allNodes[0], nil, map[string]string{readyLabel: ""}).Return(nil)

		Expect(h.handleReadyLabels(ctx, irm, selectedNodes)).To(Succeed())
		Expect(irm.Status.SuccessfulImagePullSpecs).To(BeEmpty())
	})

	It("attempts later nodes when a node update fails and returns a joined error", func() {
		ctx := context.Background()
		scheme := runtime.NewScheme()
		Expect(kmmv1beta1.AddToScheme(scheme)).To(Succeed())
		Expect(mcfgv1.Install(scheme)).To(Succeed())

		irm := newIRM(map[string]string{"kmm-test": "initramfs"}, nil, nil)
		irm.Status.SuccessfulImagePullSpecs = []string{"registry.example.com/os@sha256:old"}
		clnt := fake.NewClientBuilder().WithScheme(scheme).WithObjects(irm).Build()
		ctrl := gomock.NewController(GinkgoT())
		mockNode := node.NewMockNode(ctrl)
		h := newInitramfsModuleReconcilerHelper(clnt, nil, mockNode, nil, nil)

		readyLabel := utils.GetInitramfsModuleReadyNodeLabel(irm.Namespace, irm.Name)
		selectedNodes := []v1.Node{nodeWithKernel("n1", "6.1.0"), nodeWithKernel("n2", "6.1.0"), nodeWithKernel("n3", "6.1.0")}
		allNodes := []v1.Node{
			{ObjectMeta: metav1.ObjectMeta{Name: "n1", Annotations: map[string]string{mcfg.MachineConfigCurrentImageAnnotation: "registry.example.com/os@sha256:old"}}},
			{ObjectMeta: metav1.ObjectMeta{Name: "n2", Annotations: map[string]string{mcfg.MachineConfigCurrentImageAnnotation: "registry.example.com/os@sha256:old"}}},
			{ObjectMeta: metav1.ObjectMeta{Name: "n3", Annotations: map[string]string{mcfg.MachineConfigCurrentImageAnnotation: "registry.example.com/os@sha256:old"}}},
		}
		nodeFailure := errors.New("apiserver unavailable")
		gomock.InOrder(
			mockNode.EXPECT().GetAllNodesBySelector(ctx, nil).Return(allNodes, nil),
			mockNode.EXPECT().UpdateLabels(ctx, &allNodes[0], map[string]string{readyLabel: ""}, nil).Return(nodeFailure),
			mockNode.EXPECT().UpdateLabels(ctx, &allNodes[1], map[string]string{readyLabel: ""}, nil).Return(nil),
			mockNode.EXPECT().UpdateLabels(ctx, &allNodes[2], map[string]string{readyLabel: ""}, nil).Return(nil),
		)

		err := h.handleReadyLabels(ctx, irm, selectedNodes)
		Expect(err).To(MatchError(ContainSubstring("could not update initramfs ready label on node n1")))
	})

	It("tolerates nodes that disappeared after the list", func() {
		ctx := context.Background()
		scheme := runtime.NewScheme()
		Expect(kmmv1beta1.AddToScheme(scheme)).To(Succeed())
		Expect(mcfgv1.Install(scheme)).To(Succeed())

		irm := newIRM(map[string]string{"kmm-test": "initramfs"}, nil, nil)
		irm.Status.SuccessfulImagePullSpecs = []string{"registry.example.com/os@sha256:old"}
		clnt := fake.NewClientBuilder().WithScheme(scheme).WithObjects(irm).Build()
		ctrl := gomock.NewController(GinkgoT())
		mockNode := node.NewMockNode(ctrl)
		h := newInitramfsModuleReconcilerHelper(clnt, nil, mockNode, nil, nil)

		readyLabel := utils.GetInitramfsModuleReadyNodeLabel(irm.Namespace, irm.Name)
		selectedNodes := []v1.Node{nodeWithKernel("n1", "6.1.0"), nodeWithKernel("n2", "6.1.0")}
		allNodes := []v1.Node{
			{ObjectMeta: metav1.ObjectMeta{Name: "n1", Annotations: map[string]string{mcfg.MachineConfigCurrentImageAnnotation: "registry.example.com/os@sha256:old"}}},
			{ObjectMeta: metav1.ObjectMeta{Name: "n2", Annotations: map[string]string{mcfg.MachineConfigCurrentImageAnnotation: "registry.example.com/os@sha256:old"}}},
		}
		gomock.InOrder(
			mockNode.EXPECT().GetAllNodesBySelector(ctx, nil).Return(allNodes, nil),
			mockNode.EXPECT().UpdateLabels(ctx, &allNodes[0], map[string]string{readyLabel: ""}, nil).
				Return(apierrors.NewNotFound(schema.GroupResource{Group: "", Resource: "nodes"}, "n1")),
			mockNode.EXPECT().UpdateLabels(ctx, &allNodes[1], map[string]string{readyLabel: ""}, nil).Return(nil),
		)

		Expect(h.handleReadyLabels(ctx, irm, selectedNodes)).To(Succeed())
	})
})

var _ = Describe("initramfs MachineConfigPool and MachineOSConfig", func() {
	var (
		ctx      context.Context
		ctrl     *gomock.Controller
		clnt     *kmmclient.MockClient
		mockMCFG *mcfg.MockMCFG
		h        initramfsModuleReconcilerHelper
	)

	BeforeEach(func() {
		ctx = context.Background()
		ctrl = gomock.NewController(GinkgoT())
		clnt = kmmclient.NewMockClient(ctrl)
		mockMCFG = mcfg.NewMockMCFG(ctrl)
		h = newInitramfsModuleReconcilerHelper(clnt, nil, nil, mockMCFG, nil)
	})

	It("creates the pool without an ownerReference", func() {
		irm := newIRM(nil, nil, nil)
		var pool *mcfgv1.MachineConfigPool
		gomock.InOrder(
			expectGetNotFound(clnt, ctx, mcfg.InitramfsPoolName, &mcfgv1.MachineConfigPool{}),
			mockMCFG.EXPECT().UpdateInitramfsPool(gomock.Any(), irm),
			expectCreate(clnt, ctx, func(obj client.Object) { pool = obj.(*mcfgv1.MachineConfigPool).DeepCopy() }),
		)

		Expect(h.handleMachineConfigPool(ctx, irm)).To(Succeed())
		Expect(pool.Name).To(Equal(mcfg.InitramfsPoolName))
		Expect(pool.OwnerReferences).To(BeEmpty())
	})

	It("patches an existing pool instead of creating it again", func() {
		irm := newIRM(nil, nil, nil)
		existing := &mcfgv1.MachineConfigPool{ObjectMeta: metav1.ObjectMeta{
			Name: mcfg.InitramfsPoolName,
			UID:  "pool-uid",
		}}
		var patched *mcfgv1.MachineConfigPool
		gomock.InOrder(
			expectGetObject(clnt, ctx, existing),
			mockMCFG.EXPECT().UpdateInitramfsPool(gomock.Any(), irm).Do(
				func(pool *mcfgv1.MachineConfigPool, _ *kmmv1beta1.InitramfsModule) {
					pool.Annotations = map[string]string{"updated": "yes"}
				},
			),
			expectPatch(clnt, ctx, func(obj client.Object) { patched = obj.(*mcfgv1.MachineConfigPool).DeepCopy() }),
		)

		Expect(h.handleMachineConfigPool(ctx, irm)).To(Succeed())
		Expect(patched.UID).To(Equal(existing.UID))
		Expect(patched.Annotations).To(HaveKeyWithValue("updated", "yes"))
	})

	DescribeTable("returns pool API errors", func(failCreate bool) {
		irm := newIRM(nil, nil, nil)
		failure := errors.New("pool API failed")
		if failCreate {
			expectGetNotFound(clnt, ctx, mcfg.InitramfsPoolName, &mcfgv1.MachineConfigPool{})
			mockMCFG.EXPECT().UpdateInitramfsPool(gomock.Any(), irm)
			clnt.EXPECT().Create(ctx, gomock.AssignableToTypeOf(&mcfgv1.MachineConfigPool{})).Return(failure)
		} else {
			clnt.EXPECT().Get(ctx, client.ObjectKey{Name: mcfg.InitramfsPoolName}, gomock.AssignableToTypeOf(&mcfgv1.MachineConfigPool{})).Return(failure)
		}
		Expect(h.handleMachineConfigPool(ctx, irm)).To(MatchError(failure))
	}, Entry("get", false), Entry("create", true))

	DescribeTable("creates or patches the MachineOSConfig", func(exists, rendered, secretsConfigured bool) {
		const kernelVersion = "6.2.0"
		const kernelImage = imageRepo + "-6.2.0"
		mcfgAPI := mcfg.NewMCFG("")
		irm := newIRM(nil, nil, nil)
		expectInitramfsSecrets(clnt, ctx, irm)
		pullSecretName, pushSecretName, err := h.handleMachineOSConfigSecrets(ctx, irm)
		Expect(err).NotTo(HaveOccurred())
		existing := &mcfgv1.MachineOSConfig{ObjectMeta: metav1.ObjectMeta{
			Name:        mcfg.InitramfsMachineOSConfigName,
			UID:         "mosc-uid",
			Annotations: map[string]string{"keep": "yes"},
		}, Spec: expectedInitramfsMachineOSConfigSpec("registry.example.com/os:existing")}
		if rendered {
			Expect(mcfgAPI.UpdateInitramfsMachineOSConfig(existing, irm, kernelImage, kernelVersion, pullSecretName, pushSecretName)).To(Succeed())
		}
		if !secretsConfigured {
			existing.Spec.BaseImagePullSecret = nil
			existing.Spec.RenderedImagePushSecret = mcfgv1.ImageSecretObjectReference{}
		}
		unchanged := exists && rendered && secretsConfigured
		var actual *mcfgv1.MachineOSConfig
		if exists {
			expectGetObject(clnt, ctx, existing)
		} else {
			expectGetNotFound(clnt, ctx, mcfg.InitramfsMachineOSConfigName, &mcfgv1.MachineOSConfig{})
		}
		mockMCFG.EXPECT().UpdateInitramfsMachineOSConfig(gomock.Any(), irm, kernelImage, kernelVersion, pullSecretName, pushSecretName).
			DoAndReturn(mcfgAPI.UpdateInitramfsMachineOSConfig)
		capture := func(obj client.Object) { actual = obj.(*mcfgv1.MachineOSConfig).DeepCopy() }
		if !exists {
			expectCreate(clnt, ctx, capture)
		} else if !unchanged {
			expectPatch(clnt, ctx, capture)
		}

		Expect(h.handleMachineOSConfig(ctx, irm, kernelVersion, pullSecretName, pushSecretName)).To(Succeed())

		if unchanged {
			Expect(actual).To(BeNil())
			return
		}
		Expect(actual).NotTo(BeNil())
		Expect(actual.Name).To(Equal(mcfg.InitramfsMachineOSConfigName))
		Expect(actual.Namespace).To(BeEmpty())
		Expect(actual.OwnerReferences).To(BeEmpty())
		Expect(actual.Annotations).To(HaveKeyWithValue(mcfg.InitramfsModuleNamespaceAnnotation, irm.Namespace))
		Expect(actual.Annotations).To(HaveKeyWithValue(mcfg.InitramfsModuleNameAnnotation, irm.Name))
		Expect(actual.Spec.Containerfile).To(HaveLen(1))
		Expect(actual.Spec.Containerfile[0].ContainerfileArch).To(Equal(mcfgv1.NoArch))
		Expect(actual.Spec.Containerfile[0].Content).To(HavePrefix("FROM " + kernelImage + " AS kmod\n"))
		expectedSpec := expectedInitramfsMachineOSConfigSpec(osImageRepo + kernelVersion)
		if exists {
			Expect(actual.UID).To(Equal(existing.UID))
			Expect(actual.Annotations).To(HaveKeyWithValue("keep", "yes"))
		}
		actualSpec := actual.Spec
		actualSpec.Containerfile = nil
		Expect(actualSpec).To(Equal(expectedSpec))
	},
		Entry("create", false, false, false),
		Entry("patch", true, false, true),
		Entry("patch missing secret references", true, true, false),
		Entry("unchanged", true, true, true),
	)

	DescribeTable("propagates MachineOSConfig errors", func(stage string) {
		const kernelVersion = "6.2.0"
		irm := newIRM(nil, nil, nil)
		expectInitramfsSecrets(clnt, ctx, irm)
		pullSecretName, pushSecretName, err := h.handleMachineOSConfigSecrets(ctx, irm)
		Expect(err).NotTo(HaveOccurred())
		failure := errors.New("MachineOSConfig failed")
		if stage == "get" {
			clnt.EXPECT().Get(ctx, client.ObjectKey{Name: mcfg.InitramfsMachineOSConfigName}, gomock.AssignableToTypeOf(&mcfgv1.MachineOSConfig{})).Return(failure)
		} else {
			if stage == "patch" {
				expectGetObject(clnt, ctx, &mcfgv1.MachineOSConfig{ObjectMeta: metav1.ObjectMeta{Name: mcfg.InitramfsMachineOSConfigName}})
			} else {
				expectGetNotFound(clnt, ctx, mcfg.InitramfsMachineOSConfigName, &mcfgv1.MachineOSConfig{})
			}
			mockMCFG.EXPECT().UpdateInitramfsMachineOSConfig(
				gomock.Any(), irm, imageRepo+"-6.2.0", kernelVersion, pullSecretName, pushSecretName,
			).DoAndReturn(
				func(mosc *mcfgv1.MachineOSConfig, _ *kmmv1beta1.InitramfsModule, _, _, _, _ string) error {
					if stage == "populate" {
						return failure
					}
					mosc.Annotations = map[string]string{"updated": "yes"}
					return nil
				},
			)
			if stage == "create" {
				clnt.EXPECT().Create(ctx, gomock.AssignableToTypeOf(&mcfgv1.MachineOSConfig{})).Return(failure)
			} else if stage == "patch" {
				clnt.EXPECT().Patch(ctx, gomock.AssignableToTypeOf(&mcfgv1.MachineOSConfig{}), gomock.Any()).Return(failure)
			}
		}

		Expect(h.handleMachineOSConfig(ctx, irm, kernelVersion, pullSecretName, pushSecretName)).To(MatchError(failure))
	}, Entry("get", "get"), Entry("populate", "populate"), Entry("create", "create"), Entry("patch", "patch"))

	It("leaves the previous MachineOSConfig in place when rendering fails", func() {
		irm := newIRM(nil, nil, nil)
		irm.Spec.DirName = "/" + strings.Repeat("a", 4096)
		existing := &mcfgv1.MachineOSConfig{
			ObjectMeta: metav1.ObjectMeta{Name: mcfg.InitramfsMachineOSConfigName},
			Spec: mcfgv1.MachineOSConfigSpec{Containerfile: []mcfgv1.MachineOSContainerfile{{
				ContainerfileArch: mcfgv1.NoArch,
				Content:           "FROM " + imageRepo + "-6.1.0 AS kmod\n",
			}}},
		}
		expectGetObject(clnt, ctx, existing)
		helper := newInitramfsModuleReconcilerHelper(clnt, nil, nil, mcfg.NewMCFG(""), nil)

		Expect(helper.handleMachineOSConfig(ctx, irm, "6.2.0", mcfg.InitramfsPullSecretName, "builder-dockercfg-mco")).To(MatchError(ContainSubstring("4096")))
	})

})

var _ = Describe("InitramfsModuleReconciler resource integration", func() {
	const (
		osVersion    = "411.86.202210072320-0"
		targetKernel = "6.2.0+debug"
		targetImage  = imageRepo + "-6.2.0-debug"
	)
	dtkKey := client.ObjectKey{Namespace: "openshift", Name: "driver-toolkit"}
	var (
		ctx      context.Context
		ctrl     *gomock.Controller
		clnt     *kmmclient.MockClient
		mockMIC  *mic.MockMIC
		mockNode *node.MockNode
		r        *initramfsModuleReconciler
	)

	BeforeEach(func() {
		ctx = context.Background()
		ctrl = gomock.NewController(GinkgoT())
		clnt = kmmclient.NewMockClient(ctrl)
		mockMIC = mic.NewMockMIC(ctrl)
		mockNode = node.NewMockNode(ctrl)
		mapping := syncronizedmap.NewKernelOsDtkMapping()
		mapping.SetNodeInfo(targetKernel, osVersion)
		r = NewInitramfsModuleReconciler(clnt, mockMIC, mockNode, mcfg.NewMCFG(""), nil, mapping, "latest")
	})

	DescribeTable("creates or patches KMM resources only when the DTK-selected image is ready", func(ready, exists bool) {
		selector := map[string]string{"kmm-test": "initramfs"}
		irm := newIRM(selector, nil, nil)
		nodes := []v1.Node{nodeWithKernel("n1", "6.1.0")}
		var pool *mcfgv1.MachineConfigPool
		var mosc *mcfgv1.MachineOSConfig
		micObj := existingInitramfsMIC()
		micAPI := mic.New(clnt, nil)
		if ready {
			micAPI.SetImageStatus(micObj, targetImage, kmmv1beta1.ImageExists)
		}
		calls := []*gomock.Call{
			clnt.EXPECT().Patch(ctx, gomock.AssignableToTypeOf(&kmmv1beta1.InitramfsModule{}), gomock.Any()).DoAndReturn(
				func(_ context.Context, obj client.Object, _ client.Patch, _ ...client.PatchOption) error {
					Expect(obj.(*kmmv1beta1.InitramfsModule).Finalizers).To(ContainElement(constants.InitramfsModuleFinalizer))
					return nil
				},
			),
			clnt.EXPECT().Get(ctx, dtkKey, gomock.AssignableToTypeOf(&imagev1.ImageStream{})).DoAndReturn(
				func(_ context.Context, _ client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
					obj.(*imagev1.ImageStream).Status.Tags = []imagev1.NamedTagEventList{
						{Tag: "latest", Items: []imagev1.TagEvent{{DockerImageReference: "dtk"}}},
						{Tag: osVersion, Items: []imagev1.TagEvent{{DockerImageReference: "dtk"}}},
					}
					return nil
				},
			),
			mockNode.EXPECT().GetAllNodesBySelector(ctx, selector).Return(nodes, nil),
			expectGetNotFound(clnt, ctx, mcfg.InitramfsMachineOSConfigName, &mcfgv1.MachineOSConfig{}),
			mockNode.EXPECT().GetAllNodesBySelector(ctx, nil).Return(nil, nil),
			mockMIC.EXPECT().CreateOrPatch(
				ctx, "irm-"+irmName, irmNS,
				[]kmmv1beta1.ModuleImageSpec{{Image: targetImage, KernelVersion: targetKernel, DirName: irm.Spec.DirName}},
				irm.Spec.ImageRepoSecret, v1.PullPolicy(""), true, nil, nil, irm,
			).Return(nil),
			expectGetMIC(clnt, ctx, micObj),
			mockMIC.EXPECT().GetImageState(micObj, targetImage).DoAndReturn(micAPI.GetImageState),
		}
		poolBefore := &mcfgv1.MachineConfigPool{ObjectMeta: metav1.ObjectMeta{
			Name: mcfg.InitramfsPoolName, UID: "pool-uid", Annotations: map[string]string{"keep": "yes"},
		}}
		moscBefore := &mcfgv1.MachineOSConfig{ObjectMeta: metav1.ObjectMeta{
			Name: mcfg.InitramfsMachineOSConfigName, UID: "mosc-uid", Annotations: map[string]string{"keep": "yes"},
		}, Spec: expectedInitramfsMachineOSConfigSpec("registry.example.com/os:existing")}
		moscBefore.Spec.Containerfile = []mcfgv1.MachineOSContainerfile{{
			ContainerfileArch: mcfgv1.NoArch,
			Content:           "FROM " + imageRepo + "-6.1.0 AS kmod\n",
		}}
		if ready {
			secretCalls := expectInitramfsSecrets(clnt, ctx, irm)
			if exists {
				calls = append(calls,
					expectGetObject(clnt, ctx, poolBefore),
					expectPatch(clnt, ctx, func(obj client.Object) { pool = obj.(*mcfgv1.MachineConfigPool).DeepCopy() }),
				)
				calls = append(calls, secretCalls...)
				calls = append(calls,
					expectGetObject(clnt, ctx, moscBefore),
					expectPatch(clnt, ctx, func(obj client.Object) { mosc = obj.(*mcfgv1.MachineOSConfig).DeepCopy() }),
				)
			} else {
				calls = append(calls,
					expectGetNotFound(clnt, ctx, mcfg.InitramfsPoolName, &mcfgv1.MachineConfigPool{}),
					expectCreate(clnt, ctx, func(obj client.Object) { pool = obj.(*mcfgv1.MachineConfigPool).DeepCopy() }),
				)
				calls = append(calls, secretCalls...)
				calls = append(calls,
					expectGetNotFound(clnt, ctx, mcfg.InitramfsMachineOSConfigName, &mcfgv1.MachineOSConfig{}),
					expectCreate(clnt, ctx, func(obj client.Object) { mosc = obj.(*mcfgv1.MachineOSConfig).DeepCopy() }),
				)
			}
		}
		for i := 1; i < len(calls); i++ {
			calls[i].After(calls[i-1])
		}

		res, err := r.Reconcile(ctx, irm)

		Expect(err).NotTo(HaveOccurred())
		Expect(res).To(Equal(reconcile.Result{}))
		if ready {
			Expect(pool).NotTo(BeNil())
			Expect(mosc).NotTo(BeNil())
			Expect(pool.Name).To(Equal(mcfg.InitramfsPoolName))
			Expect(pool.Spec.NodeSelector.MatchLabels).To(Equal(selector))
			Expect(pool.OwnerReferences).To(BeEmpty())
			Expect(pool.Annotations).To(HaveKeyWithValue(mcfg.InitramfsModuleNamespaceAnnotation, irm.Namespace))
			Expect(pool.Annotations).To(HaveKeyWithValue(mcfg.InitramfsModuleNameAnnotation, irm.Name))
			Expect(mosc.Name).To(Equal(mcfg.InitramfsMachineOSConfigName))
			Expect(mosc.OwnerReferences).To(BeEmpty())
			Expect(mosc.Annotations).To(HaveKeyWithValue(mcfg.InitramfsModuleNamespaceAnnotation, irm.Namespace))
			Expect(mosc.Annotations).To(HaveKeyWithValue(mcfg.InitramfsModuleNameAnnotation, irm.Name))
			Expect(mosc.Spec.Containerfile).To(HaveLen(1))
			Expect(mosc.Spec.Containerfile[0].ContainerfileArch).To(Equal(mcfgv1.NoArch))
			Expect(mosc.Spec.Containerfile[0].Content).To(HavePrefix("FROM " + targetImage + " AS kmod\n"))
			Expect(mosc.Spec.Containerfile[0].Content).To(ContainSubstring("kv='" + targetKernel + "'"))
			expectedSpec := expectedInitramfsMachineOSConfigSpec(osImageRepo + "6.2.0-debug")
			if exists {
				Expect(pool.UID).To(Equal(poolBefore.UID))
				Expect(pool.Annotations).To(HaveKeyWithValue("keep", "yes"))
				Expect(mosc.UID).To(Equal(moscBefore.UID))
				Expect(mosc.Annotations).To(HaveKeyWithValue("keep", "yes"))
			}
			actualSpec := mosc.Spec
			actualSpec.Containerfile = nil
			Expect(actualSpec).To(Equal(expectedSpec))
		} else {
			Expect(pool).To(BeNil())
			Expect(mosc).To(BeNil())
		}
	}, Entry("only the previous image is ready", false, true), Entry("target image ready with new resources", true, false), Entry("target image ready with existing resources", true, true))

})

var _ = Describe("InitramfsModule Driver Toolkit events", func() {
	It("requests kmod images for the RHEL 10 stream on creation and upgrade, ignoring history-only updates", func() {
		const (
			firstOS     = "10.2.20261217-3"
			secondOS    = "10.2.20261219-1"
			firstKernel = "6.12.0-211.84.1.el10_2.x86_64"
			nextKernel  = "6.12.0-211.85.1.el10_2.x86_64"
			firstID     = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
			secondID    = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
			firstImage  = imageRepo + "-" + firstKernel
			nextImage   = imageRepo + "-" + nextKernel
		)
		firstImport := imagev1.TagEvent{Image: firstID, DockerImageReference: "quay.io/example/driver-toolkit@" + firstID}
		secondImport := imagev1.TagEvent{Image: secondID, DockerImageReference: "quay.io/example/driver-toolkit@" + secondID}
		rhel9Import := imagev1.TagEvent{DockerImageReference: "quay.io/example/driver-toolkit:rhel-9"}

		ctx := context.Background()
		testScheme := runtime.NewScheme()
		Expect(kmmv1beta1.AddToScheme(testScheme)).To(Succeed())
		Expect(imagev1.Install(testScheme)).To(Succeed())
		Expect(mcfgv1.Install(testScheme)).To(Succeed())

		irm := newIRM(nil, nil, nil)
		irm.UID = "initramfs-module"
		dtkKey := client.ObjectKey{Namespace: "openshift", Name: "driver-toolkit"}
		stream := &imagev1.ImageStream{
			ObjectMeta: metav1.ObjectMeta{Namespace: dtkKey.Namespace, Name: dtkKey.Name},
			Status: imagev1.ImageStreamStatus{
				Tags: []imagev1.NamedTagEventList{
					{Tag: "latest-rhel-10", Items: []imagev1.TagEvent{firstImport}},
					{Tag: firstOS, Items: []imagev1.TagEvent{firstImport}},
					{Tag: secondOS, Items: []imagev1.TagEvent{secondImport}},
					{Tag: "latest", Items: []imagev1.TagEvent{rhel9Import}},
					{Tag: "9.8.20261218-3", Items: []imagev1.TagEvent{rhel9Import}},
				},
			},
		}
		osStream := &mcfgv1.OSImageStream{
			ObjectMeta: metav1.ObjectMeta{Name: "cluster"},
			Status:     mcfgv1.OSImageStreamStatus{DefaultStream: "rhel-10"},
		}
		clnt := fake.NewClientBuilder().WithScheme(testScheme).WithObjects(irm, stream, osStream).
			WithStatusSubresource(&imagev1.ImageStream{}, &kmmv1beta1.InitramfsModule{}, &kmmv1beta1.ModuleImagesConfig{}).
			Build()

		mapping := syncronizedmap.NewKernelOsDtkMapping()
		mapping.SetNodeInfo(firstKernel, firstOS)
		mapping.SetNodeInfo(nextKernel, secondOS)
		mapping.SetNodeInfo("6.12.0-211.85.1.rt.el10_2.x86_64+rt", secondOS)
		mapping.SetNodeInfo("6.12.0-211.85.1.el10_2.aarch64+64k", secondOS)

		mocks := gomock.NewController(GinkgoT())
		nodeAPI := node.NewMockNode(mocks)
		nodeAPI.EXPECT().GetAllNodesBySelector(ctx, workerSelector).Return(nil, nil).Times(3)
		nodeAPI.EXPECT().GetAllNodesBySelector(ctx, nil).Return(nil, nil).Times(3)
		mcfgAPI := mcfg.NewMockMCFG(mocks)
		micAPI := mic.New(clnt, testScheme)
		filterAPI := filter.New(clnt, nil)
		dtkTag, err := mapping.InitramfsDTKTag(ctx, clnt)
		Expect(err).NotTo(HaveOccurred())
		r := NewInitramfsModuleReconciler(clnt, micAPI, nodeAPI, mcfgAPI, filterAPI, mapping, dtkTag)
		reconciler := reconcile.AsReconciler[*kmmv1beta1.InitramfsModule](clnt, r)

		dtkPredicate := filter.InitramfsModuleReconcilerDTKPredicate(r.dtkTag)
		dtkHandler := handler.EnqueueRequestsFromMapFunc(filterAPI.FindInitramfsModulesForDTK)
		queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[reconcile.Request]())
		DeferCleanup(queue.ShutDown)

		dispatchUpdate := func(update event.UpdateEvent) {
			if dtkPredicate.Update(update) {
				dtkHandler.Update(ctx, update, queue)
			}
		}
		reconcileRequest := func() {
			GinkgoHelper()
			Expect(queue.Len()).To(Equal(1))
			request, shutdown := queue.Get()
			Expect(shutdown).To(BeFalse())
			defer queue.Done(request)
			Expect(request.NamespacedName).To(Equal(client.ObjectKeyFromObject(irm)))
			result, err := reconciler.Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(reconcile.Result{}))
		}

		Expect(clnt.Get(ctx, dtkKey, stream)).To(Succeed())
		create := event.CreateEvent{Object: stream}
		Expect(dtkPredicate.Create(create)).To(BeTrue())
		dtkHandler.Create(ctx, create, queue)
		reconcileRequest()

		micObj, err := micAPI.Get(ctx, "irm-"+irmName, irmNS)
		Expect(err).NotTo(HaveOccurred())
		Expect(metav1.IsControlledBy(micObj, irm)).To(BeTrue())
		Expect(micObj.Spec.Images).To(Equal([]kmmv1beta1.ModuleImageSpec{
			{Image: firstImage, KernelVersion: firstKernel, DirName: irm.Spec.DirName},
		}))
		micAPI.SetImageStatus(micObj, firstImage, kmmv1beta1.ImageExists)
		Expect(clnt.Status().Update(ctx, micObj)).To(Succeed())

		nextStream := stream.DeepCopy()
		nextStream.Status.Tags[0].Items = []imagev1.TagEvent{secondImport, firstImport}
		Expect(clnt.Status().Update(ctx, nextStream)).To(Succeed())
		Expect(nextStream.Spec).To(Equal(stream.Spec))
		update := event.UpdateEvent{ObjectOld: stream, ObjectNew: nextStream}
		dispatchUpdate(update)
		reconcileRequest()

		micObj, err = micAPI.Get(ctx, "irm-"+irmName, irmNS)
		Expect(err).NotTo(HaveOccurred())
		Expect(metav1.IsControlledBy(micObj, irm)).To(BeTrue())
		Expect(micObj.Spec.Images).To(Equal([]kmmv1beta1.ModuleImageSpec{
			{Image: nextImage, KernelVersion: nextKernel, DirName: irm.Spec.DirName},
		}))
		Expect(micAPI.GetImageState(micObj, firstImage)).To(Equal(kmmv1beta1.ImageExists))
		Expect(micAPI.GetImageState(micObj, nextImage)).To(BeEmpty())

		prunedStream := nextStream.DeepCopy()
		prunedStream.Status.Tags[0].Items = prunedStream.Status.Tags[0].Items[:1]
		Expect(clnt.Status().Update(ctx, prunedStream)).To(Succeed())
		dispatchUpdate(event.UpdateEvent{ObjectOld: nextStream, ObjectNew: prunedStream})
		Expect(queue.Len()).To(BeZero())

		resourceVersion := micObj.ResourceVersion
		dispatchUpdate(update)
		reconcileRequest()
		micObj, err = micAPI.Get(ctx, "irm-"+irmName, irmNS)
		Expect(err).NotTo(HaveOccurred())
		Expect(micObj.ResourceVersion).To(Equal(resourceVersion))
	})
})

func expectedInitramfsMachineOSConfigSpec(pushSpec string) mcfgv1.MachineOSConfigSpec {
	return mcfgv1.MachineOSConfigSpec{
		MachineConfigPool:   mcfgv1.MachineConfigPoolReference{Name: mcfg.InitramfsPoolName},
		ImageBuilder:        mcfgv1.MachineOSImageBuilder{ImageBuilderType: mcfgv1.JobBuilder},
		BaseImagePullSecret: &mcfgv1.ImageSecretObjectReference{Name: mcfg.InitramfsPullSecretName},
		RenderedImagePushSecret: mcfgv1.ImageSecretObjectReference{
			Name: constants.BuilderDockercfgPrefix + "mco",
		},
		RenderedImagePushSpec: mcfgv1.ImageTagFormat(pushSpec),
	}
}

func existingInitramfsMIC() *kmmv1beta1.ModuleImagesConfig {
	return &kmmv1beta1.ModuleImagesConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "irm-" + irmName, Namespace: irmNS},
		Status: kmmv1beta1.ModuleImagesConfigStatus{
			ImagesStates: []kmmv1beta1.ModuleImageState{{
				Image:  imageRepo + "-6.1.0",
				Status: kmmv1beta1.ImageExists,
			}},
		},
	}
}

func notFound() error {
	return apierrors.NewNotFound(schema.GroupResource{}, "missing")
}

func expectGetNotFound(clnt *kmmclient.MockClient, ctx context.Context, name string, obj client.Object) *gomock.Call {
	return clnt.EXPECT().Get(ctx, client.ObjectKey{Name: name}, gomock.AssignableToTypeOf(obj)).Return(notFound())
}

func expectGetMIC(clnt *kmmclient.MockClient, ctx context.Context, src *kmmv1beta1.ModuleImagesConfig) *gomock.Call {
	return clnt.EXPECT().Get(ctx, client.ObjectKey{Name: src.GetName(), Namespace: src.GetNamespace()}, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
			src.DeepCopyInto(obj.(*kmmv1beta1.ModuleImagesConfig))
			return nil
		},
	)
}

func expectInitramfsSecrets(clnt *kmmclient.MockClient, ctx context.Context, irm *kmmv1beta1.InitramfsModule) []*gomock.Call {
	global := &v1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: constants.ClusterPullSecretNamespace, Name: constants.ClusterPullSecretName},
		Data:       map[string][]byte{v1.DockerConfigJsonKey: []byte(`{"auths":{"registry.example.com":{"auth":"global"}}}`)},
	}
	kmod := &v1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: irm.Namespace, Name: irm.Spec.ImageRepoSecret.Name},
		Data:       map[string][]byte{v1.DockerConfigJsonKey: []byte(`{"auths":{"registry.example.com":{"auth":"kmod"}}}`)},
	}
	mcoBuilder := &v1.ServiceAccount{
		ObjectMeta:       metav1.ObjectMeta{Namespace: mcfg.MachineConfigOperatorNS, Name: constants.OCPBuilderServiceAccountName},
		ImagePullSecrets: []v1.LocalObjectReference{{Name: constants.BuilderDockercfgPrefix + "mco"}},
	}

	return []*gomock.Call{
		expectGetSecret(clnt, ctx, global),
		expectGetSecret(clnt, ctx, kmod),
		expectGetServiceAccount(clnt, ctx, mcoBuilder),
		clnt.EXPECT().Patch(ctx, gomock.AssignableToTypeOf(&v1.Secret{}), client.Apply, gomock.Any()).DoAndReturn(func(_ context.Context, obj client.Object, _ client.Patch, _ ...client.PatchOption) error {
			secret := obj.(*v1.Secret)
			Expect(secret.Namespace).To(Equal(mcfg.MachineConfigOperatorNS))
			Expect(secret.Name).To(Equal(mcfg.InitramfsPullSecretName))
			Expect(secret.Type).To(Equal(v1.SecretTypeDockerConfigJson))
			Expect(secret.Data).NotTo(BeEmpty())
			return nil
		}),
	}
}

func expectGetServiceAccount(clnt *kmmclient.MockClient, ctx context.Context, src *v1.ServiceAccount) *gomock.Call {
	return clnt.EXPECT().Get(ctx, client.ObjectKey{Namespace: src.Namespace, Name: src.Name}, gomock.AssignableToTypeOf(&v1.ServiceAccount{})).DoAndReturn(
		func(_ context.Context, _ client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
			src.DeepCopyInto(obj.(*v1.ServiceAccount))
			return nil
		},
	)
}

func expectGetSecret(clnt *kmmclient.MockClient, ctx context.Context, src *v1.Secret) *gomock.Call {
	return clnt.EXPECT().Get(ctx, client.ObjectKey{Namespace: src.Namespace, Name: src.Name}, gomock.AssignableToTypeOf(&v1.Secret{})).DoAndReturn(
		func(_ context.Context, _ client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
			src.DeepCopyInto(obj.(*v1.Secret))
			return nil
		},
	)
}

func expectGetObject(clnt *kmmclient.MockClient, ctx context.Context, src client.Object) *gomock.Call {
	return clnt.EXPECT().Get(ctx, client.ObjectKey{Name: src.GetName()}, gomock.AssignableToTypeOf(src)).DoAndReturn(
		func(_ context.Context, _ client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
			switch s := src.(type) {
			case *mcfgv1.MachineConfigPool:
				s.DeepCopyInto(obj.(*mcfgv1.MachineConfigPool))
			case *mcfgv1.MachineOSConfig:
				s.DeepCopyInto(obj.(*mcfgv1.MachineOSConfig))
			}
			return nil
		},
	)
}

func expectCreate(clnt *kmmclient.MockClient, ctx context.Context, capture func(client.Object)) *gomock.Call {
	return clnt.EXPECT().Create(ctx, gomock.Any()).DoAndReturn(
		func(_ context.Context, obj client.Object, _ ...client.CreateOption) error {
			capture(obj)
			return nil
		},
	)
}

func expectPatch(clnt *kmmclient.MockClient, ctx context.Context, capture func(client.Object)) *gomock.Call {
	return clnt.EXPECT().Patch(ctx, gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, obj client.Object, _ client.Patch, _ ...client.PatchOption) error {
			capture(obj)
			return nil
		},
	)
}
