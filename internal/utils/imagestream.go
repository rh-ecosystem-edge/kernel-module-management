package utils

import imagev1 "github.com/openshift/api/image/v1"

// CurrentImageStreamTag returns the current import for the tag, or an empty event if it has no imports.
func CurrentImageStreamTag(stream *imagev1.ImageStream, name string) imagev1.TagEvent {
	for _, tag := range stream.Status.Tags {
		if tag.Tag == name && len(tag.Items) > 0 {
			return tag.Items[0]
		}
	}
	return imagev1.TagEvent{}
}
