package syncronizedmap

import (
	"context"
	"errors"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	mcfgv1 "github.com/openshift/api/machineconfiguration/v1"
	kmmclient "github.com/rh-ecosystem-edge/kernel-module-management/internal/client"
	"go.uber.org/mock/gomock"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// testing multiple methods at once because some of them doesn't have much to test
// the the others are easier to test using other methods.
var _ = Describe("SetNodeInfo+SetImageStreamInfo+GetImage", func() {

	const (
		kernelVersion  = "kernel-1.2.3"
		osImageVersion = "411.86.202210072320-0"
		dtkImage       = "quay.io/openshift-release-dev/ocp-v4.0-art-dev@sha256:111"
	)

	var (
		kodm KernelOsDtkMapping
	)

	BeforeEach(func() {
		kodm = NewKernelOsDtkMapping()
	})

	It("should return an error if the kernel doesn't exist in the map", func() {

		_, err := kodm.GetImage("kernel-non-existing")

		Expect(err).To(HaveOccurred())
	})

	It("should return an error if the kernel exist in the map but the OS mapping doesn't", func() {

		kodm.SetNodeInfo(kernelVersion, osImageVersion)

		_, err := kodm.GetImage(kernelVersion)

		Expect(err).To(HaveOccurred())
	})

	It("should work as expected", func() {

		kodm.SetNodeInfo(kernelVersion, osImageVersion)
		kodm.SetImageStreamInfo(osImageVersion, dtkImage)

		image, err := kodm.GetImage(kernelVersion)

		Expect(err).NotTo(HaveOccurred())
		Expect(image).To(Equal(dtkImage))
	})
})

var _ = Describe("KernelsForOS", func() {
	const (
		osVersion      = "411.86.202210072320-0"
		otherOSVersion = "411.86.202210072321-0"
		kernelVersion  = "kernel-1.2.3"
		realtimeKernel = "kernel-1.2.3+rt"
	)

	var mapping KernelOsDtkMapping

	BeforeEach(func() {
		mapping = NewKernelOsDtkMapping()
	})

	It("returns only the kernels registered for the requested OS", func() {
		mapping.SetNodeInfo(kernelVersion, osVersion)
		mapping.SetNodeInfo(realtimeKernel, osVersion)
		mapping.SetNodeInfo("other-kernel", otherOSVersion)

		Expect(mapping.KernelsForOS(osVersion)).To(ConsistOf(kernelVersion, realtimeKernel))
		Expect(mapping.KernelsForOS(otherOSVersion)).To(ConsistOf("other-kernel"))
		Expect(mapping.KernelsForOS("unknown-os")).To(BeEmpty())
	})

	It("returns an independent snapshot when a kernel is registered for another OS", func() {
		mapping.SetNodeInfo(kernelVersion, osVersion)
		snapshot := mapping.KernelsForOS(osVersion)
		mapping.SetNodeInfo(kernelVersion, otherOSVersion)
		mapping.SetImageStreamInfo(otherOSVersion, "new-dtk")

		Expect(snapshot).To(ConsistOf(kernelVersion))
		Expect(mapping.KernelsForOS(osVersion)).To(BeEmpty())
		Expect(mapping.KernelsForOS(otherOSVersion)).To(ConsistOf(kernelVersion))
		Expect(mapping.GetImage(kernelVersion)).To(Equal("new-dtk"))
	})
})

var _ = Describe("InitramfsDTKTag", func() {
	resource := mcfgv1.Resource("osimagestreams")

	lookup := func(defaultStream string, readErr error) (string, error) {
		ctx := context.Background()
		reader := kmmclient.NewMockClient(gomock.NewController(GinkgoT()))
		stream := mcfgv1.OSImageStream{
			Spec:   mcfgv1.OSImageStreamSpec{DefaultStream: "rhel-9"},
			Status: mcfgv1.OSImageStreamStatus{DefaultStream: defaultStream},
		}
		reader.EXPECT().Get(ctx, client.ObjectKey{Name: "cluster"}, gomock.AssignableToTypeOf(&mcfgv1.OSImageStream{})).
			SetArg(2, stream).Return(readErr)
		return NewKernelOsDtkMapping().InitramfsDTKTag(ctx, reader)
	}

	DescribeTable("selects the DTK tag from status.defaultStream", func(stream, expected string) {
		tag, err := lookup(stream, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(tag).To(Equal(expected))
	},
		Entry("RHEL 9", "rhel-9", "latest"),
		Entry("RHEL 10", "rhel-10", "latest-rhel-10"),
	)

	It("uses latest when the OSImageStream API is unavailable", func() {
		tag, err := lookup("", &meta.NoKindMatchError{GroupKind: mcfgv1.Kind("OSImageStream")})
		Expect(err).NotTo(HaveOccurred())
		Expect(tag).To(Equal("latest"))
	})

	DescribeTable("propagates read errors", func(readErr error) {
		_, err := lookup("", readErr)
		Expect(err).To(MatchError(readErr))
	},
		Entry("missing singleton", apierrors.NewNotFound(resource, "cluster")),
		Entry("forbidden", apierrors.NewForbidden(resource, "cluster", errors.New("denied"))),
		Entry("connection error", errors.New("connection refused")),
	)

	DescribeTable("rejects invalid status.defaultStream", func(stream string) {
		_, err := lookup(stream, nil)
		Expect(err).To(HaveOccurred())
	},
		Entry("missing or empty", ""),
		Entry("malformed", "rhel 10"),
		Entry("unknown", "rhel-11"),
	)
})
