package syncronizedmap

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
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
