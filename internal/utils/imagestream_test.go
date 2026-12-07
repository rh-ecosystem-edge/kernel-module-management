package utils

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	imagev1 "github.com/openshift/api/image/v1"
)

var _ = Describe("CurrentImageStreamTag", func() {
	It("returns the first import for the requested tag", func() {
		current := imagev1.TagEvent{
			Image:                "sha256:222",
			DockerImageReference: "quay.io/example/driver-toolkit@sha256:222",
			Generation:           2,
		}
		previous := imagev1.TagEvent{
			Image:                "sha256:111",
			DockerImageReference: "quay.io/example/driver-toolkit@sha256:111",
			Generation:           1,
		}
		stream := &imagev1.ImageStream{
			Status: imagev1.ImageStreamStatus{Tags: []imagev1.NamedTagEventList{
				{Tag: "latest", Items: []imagev1.TagEvent{previous}},
				{Tag: "416.94.202401010001-0", Items: []imagev1.TagEvent{current, previous}},
			}},
		}

		Expect(CurrentImageStreamTag(stream, "416.94.202401010001-0")).To(Equal(current))
	})

	DescribeTable("returns an empty event if the requested tag has no imports",
		func(tags []imagev1.NamedTagEventList) {
			stream := &imagev1.ImageStream{Status: imagev1.ImageStreamStatus{Tags: tags}}

			Expect(CurrentImageStreamTag(stream, "latest")).To(BeZero())
		},
		Entry("when the stream has no status tags", nil),
		Entry("when only another tag has an import", []imagev1.NamedTagEventList{{
			Tag:   "416.94.202401010001-0",
			Items: []imagev1.TagEvent{{Image: "sha256:111"}},
		}}),
		Entry("when the requested tag has an empty history", []imagev1.NamedTagEventList{{Tag: "latest"}}),
	)
})
