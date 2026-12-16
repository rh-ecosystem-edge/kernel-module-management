/*
Copyright 2022.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package webhook

import (
	"context"
	"fmt"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	kmmv1beta1 "github.com/rh-ecosystem-edge/kernel-module-management/api/v1beta1"
	"github.com/rh-ecosystem-edge/kernel-module-management/internal/client"
	"github.com/rh-ecosystem-edge/kernel-module-management/internal/constants"
	"github.com/rh-ecosystem-edge/kernel-module-management/internal/utils"
	"go.uber.org/mock/gomock"
	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func getLengthAfterSlash(s string) int {
	before, after, found := strings.Cut(s, "/")

	if found {
		return len(after)
	}

	return len(before)
}

var (
	validModule = kmmv1beta1.Module{
		Spec: kmmv1beta1.ModuleSpec{
			ModuleLoader: &kmmv1beta1.ModuleLoaderSpec{
				Container: kmmv1beta1.ModuleLoaderContainerSpec{
					Modprobe: kmmv1beta1.ModprobeSpec{
						ModuleName: "mod-name",
					},
					KernelMappings: []kmmv1beta1.KernelMapping{
						{Regexp: "valid-regexp", ContainerImage: "image-url:mytag"},
					},
				},
			},
		},
	}

	moduleWebhook = NewModuleValidator(GinkgoLogr)
)

var _ = Describe("maxCombinedLength", func() {
	It("should be the accurate maximum length", func() {
		const maxLabelLength = 63

		baseLength := getLengthAfterSlash(
			utils.GetModuleVersionLabelName("", ""),
		)

		if l := getLengthAfterSlash(utils.GetWorkerPodVersionLabelName("", "")); l > baseLength {
			baseLength = l
		}

		if l := getLengthAfterSlash(utils.GetDevicePluginVersionLabelName("", "")); l > baseLength {
			baseLength = l
		}

		Expect(maxCombinedLength).To(Equal(maxLabelLength - baseLength))
	})
})

var _ = Describe("validateImageFormat", func() {

	It("should fail if no tag or digest were specified", func() {

		Expect(
			validateImageFormat("image-ur"),
		).To(HaveOccurred())
	})

	It("should work if a tag or digest were specified", func() {

		Expect(
			validateImageFormat("image-url:tag"),
		).NotTo(HaveOccurred())

		Expect(
			validateImageFormat("image-url@sha256:xxxxxxxxxxxx"),
		).NotTo(HaveOccurred())
	})
})

var _ = Describe("validateModuleLoaderContainerSpec", func() {
	It("should pass when there are not kernel mappings", func() {
		Expect(
			validateModuleLoaderContainerSpec(kmmv1beta1.ModuleLoaderContainerSpec{}),
		).NotTo(
			HaveOccurred(),
		)
	})

	It("should fail if the containerImage doesn't contain a sha or tag", func() {

		containerSpec := kmmv1beta1.ModuleLoaderContainerSpec{
			ContainerImage: "image-url",
			KernelMappings: []kmmv1beta1.KernelMapping{
				{Regexp: "valid-regexp"},
			},
		}

		Expect(
			validateModuleLoaderContainerSpec(containerSpec),
		).To(
			MatchError(
				ContainSubstring("failed to validate image format"),
			),
		)
	})

	It("should pass when regexp,literal and containerImage are valid", func() {
		containerSpec1 := kmmv1beta1.ModuleLoaderContainerSpec{
			KernelMappings: []kmmv1beta1.KernelMapping{
				{Regexp: "valid-regexp", ContainerImage: "image-url:mytag"},
				{Regexp: "^.*$", ContainerImage: "image-url:mytag"},
			},
		}

		Expect(validateModuleLoaderContainerSpec(containerSpec1)).ToNot(HaveOccurred())

		containerSpec2 := kmmv1beta1.ModuleLoaderContainerSpec{
			ContainerImage: "image-url:mytag",
			KernelMappings: []kmmv1beta1.KernelMapping{
				{Regexp: "valid-regexp"},
			},
		}

		Expect(validateModuleLoaderContainerSpec(containerSpec2)).ToNot(HaveOccurred())

		containerSpec3 := kmmv1beta1.ModuleLoaderContainerSpec{
			ContainerImage: "image-url:mytag",
			KernelMappings: []kmmv1beta1.KernelMapping{
				{Literal: "any-value"},
			},
		}
		Expect(validateModuleLoaderContainerSpec(containerSpec3)).ToNot(HaveOccurred())
	})

	It("should fail when an invalid regex is found", func() {
		containerSpec := kmmv1beta1.ModuleLoaderContainerSpec{
			KernelMappings: []kmmv1beta1.KernelMapping{
				{Regexp: "*-invalid-regexp"},
			},
		}

		Expect(
			validateModuleLoaderContainerSpec(containerSpec),
		).To(
			MatchError(
				ContainSubstring("invalid regexp"),
			),
		)
	})

	It("should fail when literal and regex are set", func() {
		containerSpec := kmmv1beta1.ModuleLoaderContainerSpec{
			KernelMappings: []kmmv1beta1.KernelMapping{
				{Regexp: "^valid-regexp$", Literal: "any-value"},
			},
		}

		Expect(
			validateModuleLoaderContainerSpec(containerSpec),
		).To(
			MatchError(
				ContainSubstring("regexp and literal are mutually exclusive properties at kernelMappings"),
			),
		)
	})

	It("should fail when neither literal and regex are set", func() {
		containerSpec := kmmv1beta1.ModuleLoaderContainerSpec{
			KernelMappings: []kmmv1beta1.KernelMapping{
				{ContainerImage: "image-url"},
			},
		}

		Expect(
			validateModuleLoaderContainerSpec(containerSpec),
		).To(
			MatchError(
				ContainSubstring("regexp or literal must be set at kernelMappings"),
			),
		)
	})

	It("should fail when a kernel-mapping has invalid containerName", func() {
		containerSpec := kmmv1beta1.ModuleLoaderContainerSpec{
			KernelMappings: []kmmv1beta1.KernelMapping{
				{Regexp: "valid-regexp"},
			},
		}

		Expect(
			validateModuleLoaderContainerSpec(containerSpec),
		).To(
			MatchError(
				ContainSubstring("missing spec.moduleLoader.container.kernelMappings"),
			),
		)
	})

	It("should fail when a kernel-mapping has invalid containerName", func() {
		containerSpec := kmmv1beta1.ModuleLoaderContainerSpec{
			KernelMappings: []kmmv1beta1.KernelMapping{
				{Regexp: "valid-regexp", ContainerImage: "image-url"},
			},
		}

		Expect(
			validateModuleLoaderContainerSpec(containerSpec),
		).To(
			MatchError(
				ContainSubstring("failed to validate image format"),
			),
		)
	})

	DescribeTable("should fail when InTreeModulesToRemove and InTreeModuleToRemove both defined",
		func(inTreeModulesInContainer, inTreeModuleInContainer, inTreeModulesInKM, inTreeModuleInKM bool) {
			containerSpec := kmmv1beta1.ModuleLoaderContainerSpec{}
			km := kmmv1beta1.KernelMapping{ContainerImage: "image-url"}

			if inTreeModulesInContainer {
				containerSpec.InTreeModulesToRemove = []string{"some value"}
			}
			if inTreeModuleInContainer {
				containerSpec.InTreeModuleToRemove = "some value" //nolint:staticcheck
			}
			if inTreeModulesInKM {
				km.InTreeModulesToRemove = []string{"some value"}
			}
			if inTreeModuleInKM {
				km.InTreeModuleToRemove = "some value" //nolint:staticcheck
			}
			containerSpec.KernelMappings = []kmmv1beta1.KernelMapping{km}

			err := validateModuleLoaderContainerSpec(containerSpec)
			Expect(err).ToNot(BeNil())
		},
		Entry("InTreeModulesToRemove and InTreeModuleToRemove set in containerspec", true, true, false, false),
		Entry("InTreeModulesToRemove and InTreeModuleToRemove set in kernel mapping", false, false, true, true),
		Entry("InTreeModulesToRemove set in container spec, InTreeModuleToRemove set in kernel mapping", true, false, false, true),
		Entry("InTreeModuleToRemove set in container spec, InTreeModulesToRemove set in kernel mapping", true, false, true, false),
	)

})

var _ = Describe("validateModprobe", func() {
	It("should fail when moduleName and rawArgs are missing", func() {
		Expect(
			validateModprobe(kmmv1beta1.ModprobeSpec{}),
		).To(
			MatchError(
				ContainSubstring("load and unload rawArgs must be set when moduleName is unset"),
			),
		)
	})

	It("should fail when rawArgs.load is empty and moduleName is not set", func() {
		modprobe := kmmv1beta1.ModprobeSpec{
			RawArgs: &kmmv1beta1.ModprobeArgs{
				Load:   []string{},
				Unload: []string{"arg"},
			},
		}

		Expect(
			validateModprobe(modprobe),
		).To(
			MatchError(
				ContainSubstring("load and unload rawArgs must be set when moduleName is unset"),
			),
		)
	})

	It("should fail when rawArgs and moduleName are set", func() {
		modprobe := kmmv1beta1.ModprobeSpec{
			ModuleName: "mod-name",
			RawArgs: &kmmv1beta1.ModprobeArgs{
				Load:   []string{"arg"},
				Unload: []string{"arg"},
			},
		}

		Expect(
			validateModprobe(modprobe),
		).To(
			MatchError(
				ContainSubstring("rawArgs cannot be set when moduleName is set"),
			),
		)
	})

	It("should fail when rawArgs.unload is empty and moduleName is not set", func() {
		modprobe := kmmv1beta1.ModprobeSpec{
			RawArgs: &kmmv1beta1.ModprobeArgs{
				Load:   []string{"arg"},
				Unload: []string{},
			},
		}

		Expect(
			validateModprobe(modprobe),
		).To(
			MatchError(
				ContainSubstring("load and unload rawArgs must be set when moduleName is unset"),
			),
		)
	})

	It("should pass when rawArgs has load and unload values and moduleName is not set", func() {
		modprobe := kmmv1beta1.ModprobeSpec{
			RawArgs: &kmmv1beta1.ModprobeArgs{
				Load:   []string{"arg"},
				Unload: []string{"arg"},
			},
		}

		Expect(
			validateModprobe(modprobe),
		).NotTo(
			HaveOccurred(),
		)
	})

	It("should pass when modprobe has moduleName and rawArgs are not set", func() {
		modprobe := kmmv1beta1.ModprobeSpec{ModuleName: "module-name"}

		Expect(
			validateModprobe(modprobe),
		).NotTo(
			HaveOccurred(),
		)
	})

	It("should fail when ModulesLoadingOrder is defined but is length is < 2", func() {
		modprobe := kmmv1beta1.ModprobeSpec{
			ModuleName:          "module-name",
			ModulesLoadingOrder: []string{"test"},
		}

		Expect(
			validateModprobe(modprobe),
		).To(
			HaveOccurred(),
		)
	})

	It("should fail when ModulesLoadingOrder is defined but moduleName is empty", func() {
		modprobe := kmmv1beta1.ModprobeSpec{ModulesLoadingOrder: make([]string, 0)}

		Expect(
			validateModprobe(modprobe),
		).To(
			HaveOccurred(),
		)
	})

	It("should fail when ModulesLoadingOrder is defined but its first element is not moduleName", func() {
		modprobe := kmmv1beta1.ModprobeSpec{
			ModulesLoadingOrder: []string{"test1", "test2"},
		}

		Expect(
			validateModprobe(modprobe),
		).To(
			HaveOccurred(),
		)
	})

	It("should fail when ModulesLoadingOrder contains duplicates", func() {
		const moduleName = "module-name"

		modprobe := kmmv1beta1.ModprobeSpec{
			ModuleName:          moduleName,
			ModulesLoadingOrder: []string{moduleName, "test", "test"},
		}

		Expect(
			validateModprobe(modprobe),
		).To(
			HaveOccurred(),
		)
	})
})

var _ = Describe("validateFilesToSign", func() {
	It("should pass when no Sign section is set", func() {
		Expect(validateFilesToSign(kmmv1beta1.ModuleLoaderContainerSpec{})).To(Succeed())
	})

	for _, section := range []string{"global", "kernel mapping"} {
		Context(section+" Sign section", func() {
			DescribeTable("should validate normalized paths against dirName",
				func(dirName string, filesToSign []string, errExpected bool) {
					sign := &kmmv1beta1.Sign{FilesToSign: filesToSign}
					container := kmmv1beta1.ModuleLoaderContainerSpec{
						Modprobe: kmmv1beta1.ModprobeSpec{DirName: dirName},
					}
					errPrefix := "global Sign: "
					if section == "global" {
						container.Sign = sign
					} else {
						container.KernelMappings = []kmmv1beta1.KernelMapping{{}, {Sign: sign}}
						errPrefix = "kernelMappings[1].Sign: "
					}

					err := validateFilesToSign(container)
					if errExpected {
						Expect(err).To(MatchError(HavePrefix(errPrefix)))
					} else {
						Expect(err).To(Succeed())
					}
				},
				Entry("default directory", "/opt", []string{"/opt/module.ko"}, false),
				Entry("normalized path under default directory", "/opt", []string{"/opt/lib/../module.ko"}, false),
				Entry("path outside default directory", "/opt", []string{"/etc/module.ko"}, true),
				Entry("path escaping default directory", "/opt", []string{"/opt/../etc/module.ko"}, true),
				Entry("custom directory", "/modules", []string{"/modules/module.ko"}, false),
				Entry("path outside custom directory", "/modules", []string{"/opt/module.ko"}, true),
				Entry("path escaping custom directory", "/modules", []string{"/modules/../outside.ko"}, true),
				Entry("nested path escaping custom directory", "/modules", []string{"/modules/lib/../../outside.ko"}, true),
				Entry("similar directory prefix", "/modules", []string{"/modules-other/module.ko"}, true),
				Entry("normalized file path", "/modules", []string{"/modules//lib/./../module.ko"}, false),
				Entry("file path normalizes into directory", "/modules", []string{"/tmp/../modules/module.ko"}, false),
				Entry("directory is not normalized", "/opt/../modules//", []string{"/modules/module.ko"}, true),
				Entry("directory itself", "/modules", []string{"/modules"}, true),
				Entry("path resolving to directory itself", "/modules", []string{"/modules/lib/.."}, true),
				Entry("root directory itself", "/", []string{"/"}, true),
				Entry("relative file path", "/modules", []string{"modules/module.ko"}, true),
				Entry("empty file path", "/modules", []string{""}, true),
				Entry("nil file list", "/modules", nil, true),
				Entry("empty file list", "/modules", []string{}, true),
				Entry("glob patterns", "/modules", []string{"/modules/lib/*/kernel/*.ko", "/modules/module?.ko"}, false),
				Entry("invalid path after a valid path", "/modules", []string{"/modules/module.ko", "/modules/../outside.ko"}, true),
			)
		})
	}
})

var _ = Describe("validateModule", func() {
	chars21 := strings.Repeat("a", 21)

	DescribeTable("should validate signing paths through admission",
		func(kernelMapping, update bool, filePath string, errExpected bool) {
			mod := validModule.DeepCopy()
			container := &mod.Spec.ModuleLoader.Container
			container.Modprobe.DirName = "/opt"
			sign := &kmmv1beta1.Sign{FilesToSign: []string{filePath}}
			if kernelMapping {
				container.KernelMappings[0].Sign = sign
			} else {
				container.Sign = sign
			}

			var err error
			if update {
				_, err = moduleWebhook.ValidateUpdate(context.TODO(), validModule.DeepCopy(), mod)
			} else {
				_, err = moduleWebhook.ValidateCreate(context.TODO(), mod)
			}
			if errExpected {
				Expect(err).To(MatchError(ContainSubstring("must be under dirName")))
			} else {
				Expect(err).To(Succeed())
			}
		},
		Entry("create with a valid global signing path", false, false, "/opt/lib/../module.ko", false),
		Entry("create with an escaping global signing path", false, false, "/opt/../etc/module.ko", true),
		Entry("create with a valid kernel mapping signing path", true, false, "/opt/lib/../module.ko", false),
		Entry("create with an escaping kernel mapping signing path", true, false, "/opt/../etc/module.ko", true),
		Entry("update with a valid global signing path", false, true, "/opt/lib/../module.ko", false),
		Entry("update with an escaping global signing path", false, true, "/opt/../etc/module.ko", true),
		Entry("update with a valid kernel mapping signing path", true, true, "/opt/lib/../module.ko", false),
		Entry("update with an escaping kernel mapping signing path", true, true, "/opt/../etc/module.ko", true),
	)

	DescribeTable(
		"should work as expected",
		func(name, ns string, errExpected bool) {
			mod := validModule
			mod.Name = name
			mod.Namespace = ns

			_, err := validateModule(&mod)
			exp := Expect(err)

			if errExpected {
				exp.To(HaveOccurred())
			} else {
				exp.NotTo(HaveOccurred())
			}
		},
		Entry("not too long", "name", "ns", false),
		Entry("too long", chars21, chars21, true),
	)
	It("should pass when moduleLoader is not defined", func() {
		mod := validModule
		mod.Spec.ModuleLoader = nil
		_, err := validateModule(&mod)
		Expect(err).NotTo(HaveOccurred())
	})

	It("should reject startupProbe on devicePlugin initContainer", func() {
		mod := validModule
		mod.Spec.DevicePlugin = &kmmv1beta1.DevicePluginSpec{
			Container: kmmv1beta1.DevicePluginContainerSpec{
				Image: "plugin:latest",
			},
			InitContainer: &kmmv1beta1.DevicePluginContainerSpec{
				Image:        "init:latest",
				StartupProbe: &v1.Probe{},
			},
		}
		_, err := validateModule(&mod)
		Expect(err).To(MatchError(ContainSubstring("spec.devicePlugin.initContainer.startupProbe is not supported")))
	})

	It("should reject livenessProbe on devicePlugin initContainer", func() {
		mod := validModule
		mod.Spec.DevicePlugin = &kmmv1beta1.DevicePluginSpec{
			Container: kmmv1beta1.DevicePluginContainerSpec{
				Image: "plugin:latest",
			},
			InitContainer: &kmmv1beta1.DevicePluginContainerSpec{
				Image:         "init:latest",
				LivenessProbe: &v1.Probe{},
			},
		}
		_, err := validateModule(&mod)
		Expect(err).To(MatchError(ContainSubstring("spec.devicePlugin.initContainer.livenessProbe is not supported")))
	})
})

var _ = Describe("ValidateCreate", func() {
	ctx := context.TODO()

	It("should pass when all conditions are met", func() {
		mod := validModule

		_, err := moduleWebhook.ValidateCreate(ctx, &mod)
		Expect(err).ToNot(HaveOccurred())
	})

	It("should fail when validating kernel mappings regexps", func() {
		mod := &kmmv1beta1.Module{
			Spec: kmmv1beta1.ModuleSpec{
				ModuleLoader: &kmmv1beta1.ModuleLoaderSpec{
					Container: kmmv1beta1.ModuleLoaderContainerSpec{
						KernelMappings: []kmmv1beta1.KernelMapping{
							{Regexp: "*-invalid-regexp"},
						},
					},
				},
			},
		}

		_, err := moduleWebhook.ValidateCreate(ctx, mod)
		Expect(err).To(
			MatchError(
				ContainSubstring("failed to validate kernel mappings"),
			),
		)
	})
})

var _ = Describe("ModuleValidator_validateNamespace", func() {
	ctx := context.Background()
	key := types.NamespacedName{Namespace: "operator", Name: "custom-kmm-config"}
	var (
		reader    *client.MockClient
		validator *ModuleValidator
		mod       *kmmv1beta1.Module
	)

	BeforeEach(func() {
		reader = client.NewMockClient(gomock.NewController(GinkgoT()))
		validator = NewModuleValidator(GinkgoLogr)
		validator.configReader = reader
		validator.configMap = key
		mod = validModule.DeepCopy()
		mod.Name, mod.Namespace = "driver", "hardware"
	})

	expectGet := func() *gomock.Call {
		return reader.EXPECT().Get(ctx, key, gomock.AssignableToTypeOf(&v1.ConfigMap{}))
	}
	expectConfig := func(yaml string) {
		expectGet().SetArg(2, v1.ConfigMap{Data: map[string]string{"controller_config.yaml": yaml}})
	}

	It("reads the current operator ConfigMap once per create or update", func() {
		missing := apierrors.NewNotFound(v1.Resource("configmaps"), key.Name)
		expectGet().Return(missing)
		_, err := validator.ValidateCreate(ctx, mod)
		Expect(err).NotTo(HaveOccurred())

		expectConfig("allowedNamespaces: [drivers, hardware-extra]")
		_, err = validator.ValidateCreate(ctx, mod)
		Expect(err).To(MatchError(ContainSubstring(`namespace "hardware" is not in KMM's allowedNamespaces`)))

		expectConfig("allowedNamespaces: [drivers, hardware]")
		_, err = validator.ValidateUpdate(ctx, mod, mod.DeepCopy())
		Expect(err).NotTo(HaveOccurred())

		expectConfig("allowedNamespaces: [drivers]")
		_, err = validator.ValidateUpdate(ctx, mod, mod.DeepCopy())
		Expect(err).To(MatchError(ContainSubstring("allowedNamespaces")))

		expectGet().Return(missing)
		_, err = validator.ValidateUpdate(ctx, mod, mod.DeepCopy())
		Expect(err).NotTo(HaveOccurred())
	})

	DescribeTable("allows all namespaces when the list is empty or omitted", func(yaml string) {
		expectConfig(yaml)
		_, err := validator.ValidateCreate(ctx, mod)
		Expect(err).NotTo(HaveOccurred())
	},
		Entry("omitted", "webhook: {port: 9443}"),
		Entry("empty", "allowedNamespaces: []"),
		Entry("null", "allowedNamespaces:"),
	)

	It("still validates the Module spec in an allowed namespace", func() {
		expectConfig("allowedNamespaces: [hardware]")
		mod.Spec.ModuleLoader.Container.KernelMappings[0].Regexp = "*-invalid-regexp"
		_, err := validator.ValidateCreate(ctx, mod)
		Expect(err).To(MatchError(ContainSubstring("failed to validate kernel mappings")))
	})

	It("rejects writes when the override cannot be read or decoded", func() {
		expectGet().Return(fmt.Errorf("API unavailable"))
		_, err := validator.ValidateCreate(ctx, mod)
		Expect(apierrors.IsInternalError(err)).To(BeTrue())

		expectGet().SetArg(2, v1.ConfigMap{})
		_, err = validator.ValidateCreate(ctx, mod)
		Expect(apierrors.IsInternalError(err)).To(BeTrue())

		expectConfig("allowedNamespaces: [")
		_, err = validator.ValidateUpdate(ctx, mod, mod.DeepCopy())
		Expect(apierrors.IsInternalError(err)).To(BeTrue())

		expectConfig("allowedNamespaces: [hardware]")
		_, err = validator.ValidateCreate(ctx, mod)
		Expect(err).NotTo(HaveOccurred())
	})

	It("blocks finalizer removal until the namespace is allowed again", func() {
		now := metav1.Now()
		mod.DeletionTimestamp = &now
		mod.Finalizers = []string{constants.ModuleFinalizer}
		updated := mod.DeepCopy()
		updated.Finalizers = nil

		expectConfig("allowedNamespaces: [drivers]")
		_, err := validator.ValidateUpdate(ctx, mod, updated)
		Expect(err).To(MatchError(ContainSubstring(`namespace "hardware" is not in KMM's allowedNamespaces`)))

		expectConfig("allowedNamespaces: [drivers, hardware]")
		_, err = validator.ValidateUpdate(ctx, mod, updated)
		Expect(err).NotTo(HaveOccurred())
	})
})

var _ = Describe("ValidateUpdate", func() {
	ctx := context.TODO()

	It("should pass when all conditions are met", func() {
		mod1 := &kmmv1beta1.Module{
			Spec: kmmv1beta1.ModuleSpec{
				ModuleLoader: &kmmv1beta1.ModuleLoaderSpec{
					Container: kmmv1beta1.ModuleLoaderContainerSpec{
						Modprobe: kmmv1beta1.ModprobeSpec{
							ModuleName: "module-name",
						},
						ContainerImage: "image-url:mytag",
						KernelMappings: []kmmv1beta1.KernelMapping{
							{Regexp: "valid-regexp"},
						},
					},
				},
			},
		}

		mod2 := &kmmv1beta1.Module{
			Spec: kmmv1beta1.ModuleSpec{
				ModuleLoader: &kmmv1beta1.ModuleLoaderSpec{
					Container: kmmv1beta1.ModuleLoaderContainerSpec{
						Modprobe: kmmv1beta1.ModprobeSpec{
							RawArgs: &kmmv1beta1.ModprobeArgs{
								Load: []string{"arg-1"}, Unload: []string{"arg-1"},
							},
						},
						ContainerImage: "image-url:mytag",
						KernelMappings: []kmmv1beta1.KernelMapping{
							{Regexp: "valid-regexp"},
						},
					},
				},
			},
		}

		_, err1 := moduleWebhook.ValidateUpdate(ctx, mod1, mod2)
		Expect(err1).ToNot(HaveOccurred())
	})

	It("should fail when validating kernel mappings regexps", func() {
		mod := &kmmv1beta1.Module{
			Spec: kmmv1beta1.ModuleSpec{
				ModuleLoader: &kmmv1beta1.ModuleLoaderSpec{
					Container: kmmv1beta1.ModuleLoaderContainerSpec{
						KernelMappings: []kmmv1beta1.KernelMapping{
							{Regexp: "*-invalid-regexp"},
						},
					},
				},
			},
		}

		old := &kmmv1beta1.Module{
			Spec: kmmv1beta1.ModuleSpec{
				ModuleLoader: &kmmv1beta1.ModuleLoaderSpec{
					Container: kmmv1beta1.ModuleLoaderContainerSpec{
						Modprobe:       kmmv1beta1.ModprobeSpec{ModuleName: "module-name"},
						ContainerImage: "image-url:mytag",
						KernelMappings: []kmmv1beta1.KernelMapping{
							{Regexp: "valid-regexp"},
						},
					},
				},
			},
		}

		_, err := moduleWebhook.ValidateUpdate(ctx, old, mod)
		Expect(err).
			To(
				MatchError(
					ContainSubstring("failed to validate kernel mappings"),
				),
			)
	})

	DescribeTable(
		"version updates",
		func(oldVersion, newVersion string, errorExpected bool) {
			old := validModule
			oldModuleLoader := *old.Spec.ModuleLoader
			old.Spec.ModuleLoader = &oldModuleLoader
			old.Spec.ModuleLoader.Container.Version = oldVersion

			new := validModule
			newModuleLoader := *new.Spec.ModuleLoader
			new.Spec.ModuleLoader = &newModuleLoader
			new.Spec.ModuleLoader.Container.Version = newVersion

			_, err := moduleWebhook.ValidateUpdate(ctx, &old, &new)
			exp := Expect(err)

			if errorExpected {
				exp.To(HaveOccurred())
			} else {
				exp.NotTo(HaveOccurred())
			}
		},
		Entry(nil, "v1", "", true),
		Entry(nil, "", "v2", true),
		Entry(nil, "", "", false),
		Entry(nil, "v1", "v2", false),
	)

	DescribeTable(
		"moduleLoader presence updates",
		func(oldHasLoader, newHasLoader, hasDevicePlugin, errorExpected bool) {
			old := validModule
			new := validModule
			if hasDevicePlugin {
				old.Spec.DevicePlugin = &kmmv1beta1.DevicePluginSpec{}
				new.Spec.DevicePlugin = &kmmv1beta1.DevicePluginSpec{}
			}
			if !oldHasLoader {
				old.Spec.ModuleLoader = nil
			}
			if !newHasLoader {
				new.Spec.ModuleLoader = nil
			}

			_, err := moduleWebhook.ValidateUpdate(ctx, &old, &new)

			if errorExpected {
				Expect(err).To(MatchError(ContainSubstring("cannot add or remove spec.moduleLoader")))
			} else {
				Expect(err).NotTo(HaveOccurred())
			}
		},
		Entry("remove loader from a device-plugin Module", true, false, true, true),
		Entry("add loader to a device-plugin Module", false, true, true, true),
		Entry("keep loader on a device-plugin Module", true, true, true, false),
		Entry("keep omitted loader on a device-plugin Module", false, false, true, false),
		Entry("remove loader when device plugin is not set", true, false, false, true),
		Entry("add loader when device plugin is not set", false, true, false, true),
		Entry("keep loader when device plugin is not set", true, true, false, false),
	)
})

var _ = Describe("ValidateDelete", func() {
	It("should do nothing and return always nil", func() {
		_, err := moduleWebhook.ValidateDelete(context.TODO(), &kmmv1beta1.Module{})
		Expect(err).To(MatchError(NotImplemented))
	})
})

var _ = Describe("validateTolerations", func() {
	It("should fail when Module has an invalid toleration effect", func() {
		tolerations := []v1.Toleration{
			{
				Key: "Test-Key1", Operator: v1.TolerationOpEqual, Value: "Test-Value1", Effect: v1.TaintEffectPreferNoSchedule,
			},
			{
				Key: "Test-Key2", Operator: v1.TolerationOpExists, Effect: "Invalid-Effect",
			},
		}

		err := validateTolerations(tolerations)
		Expect(err).To(HaveOccurred())
	})

	It("should fail when Module has an invalid toleration operator", func() {
		tolerations := []v1.Toleration{
			{
				Key: "Test-Key1", Operator: v1.TolerationOpEqual, Value: "Test-Value1", Effect: v1.TaintEffectPreferNoSchedule,
			},
			{
				Key: "Test-Key2", Operator: "Invalid-operator-value", Value: "Test-Value2", Effect: v1.TaintEffectNoExecute,
			},
		}

		err := validateTolerations(tolerations)
		Expect(err).To(HaveOccurred())
	})

	It("should fail when toleration has non empty value and Exists operator", func() {
		tolerations := []v1.Toleration{
			{
				Key: "Test-Key1", Operator: v1.TolerationOpEqual, Value: "Test-Value1", Effect: v1.TaintEffectPreferNoSchedule,
			},
			{
				Key: "Test-Key2", Operator: v1.TolerationOpExists, Value: "Test-Value2", Effect: v1.TaintEffectNoExecute,
			},
		}

		err := validateTolerations(tolerations)
		Expect(err).To(HaveOccurred())
	})

	It("should work when all tolerations have valid effects", func() {
		tolerations := []v1.Toleration{
			{
				Key: "Test-Key1", Operator: v1.TolerationOpExists, Effect: v1.TaintEffectPreferNoSchedule,
			},
			{
				Key: "Test-Key2", Operator: v1.TolerationOpEqual, Value: "Test-Value", Effect: v1.TaintEffectNoSchedule,
			},
			{
				Key: "Test-Key3", Operator: v1.TolerationOpEqual, Value: "Test-Value", Effect: v1.TaintEffectNoExecute,
			},
		}

		err := validateTolerations(tolerations)
		Expect(err).To(Not(HaveOccurred()))
	})

	It("should fail when toleration has an invalid key format", func() {
		tolerations := []v1.Toleration{
			{
				Key: "Invalid Key!", Operator: v1.TolerationOpEqual, Value: "Test-Value",
			},
		}

		err := validateTolerations(tolerations)
		Expect(err).To(HaveOccurred())
	})

	It("should fail when toleration has empty key with an invalid operator", func() {
		tolerations := []v1.Toleration{
			{
				Key: "", Operator: v1.TolerationOpEqual, Value: "Test-Value",
			},
		}

		err := validateTolerations(tolerations)
		Expect(err).To(HaveOccurred())
	})

	It("should fail when TolerationSeconds is set but Effect is not NoExecute", func() {
		tolSecs := int64(30)
		tolerations := []v1.Toleration{
			{
				Key: "Test-Key", Operator: v1.TolerationOpEqual, Value: "Test-Value", Effect: v1.TaintEffectNoSchedule, TolerationSeconds: &tolSecs,
			},
		}

		err := validateTolerations(tolerations)
		Expect(err).To(HaveOccurred())
	})

	It("should pass when TolerationSeconds is set with NoExecute effect", func() {
		tolSecs := int64(60)
		tolerations := []v1.Toleration{
			{
				Key: "Test-Key", Operator: v1.TolerationOpEqual, Value: "Test-Value", Effect: v1.TaintEffectNoExecute, TolerationSeconds: &tolSecs,
			},
		}

		err := validateTolerations(tolerations)
		Expect(err).To(Not(HaveOccurred()))
	})

	It("should fail when an invalid effect is provided", func() {
		tolerations := []v1.Toleration{
			{
				Key: "Test-Key", Operator: v1.TolerationOpExists, Effect: "Invalid-Effect",
			},
		}

		err := validateTolerations(tolerations)
		Expect(err).To(HaveOccurred())
	})

	It("should fail when operator is not Equal or Exists", func() {
		tolerations := []v1.Toleration{
			{
				Key: "Test-Key", Operator: "InvalidOperator", Value: "Test-Value",
			},
		}

		err := validateTolerations(tolerations)
		Expect(err).To(HaveOccurred())
	})

	It("should pass with an empty toleration list", func() {
		var tolerations []v1.Toleration

		err := validateTolerations(tolerations)
		Expect(err).To(Not(HaveOccurred()))
	})
})

var _ = Describe("validateDevicePluginVolumes", func() {
	It("should accept nil DevicePlugin", func() {
		Expect(validateDevicePluginVolumes(nil)).NotTo(HaveOccurred())
	})

	It("should accept DevicePlugin with no volumes", func() {
		dp := &kmmv1beta1.DevicePluginSpec{
			Container: kmmv1beta1.DevicePluginContainerSpec{Image: "img:tag"},
		}
		Expect(validateDevicePluginVolumes(dp)).NotTo(HaveOccurred())
	})

	It("should accept non-hostPath volumes", func() {
		dp := &kmmv1beta1.DevicePluginSpec{
			Container: kmmv1beta1.DevicePluginContainerSpec{Image: "img:tag"},
			Volumes: []v1.Volume{
				{
					Name: "config",
					VolumeSource: v1.VolumeSource{
						ConfigMap: &v1.ConfigMapVolumeSource{
							LocalObjectReference: v1.LocalObjectReference{Name: "my-cm"},
						},
					},
				},
			},
		}
		Expect(validateDevicePluginVolumes(dp)).NotTo(HaveOccurred())
	})

	It("should accept hostPath volumes under /dev", func() {
		dp := &kmmv1beta1.DevicePluginSpec{
			Container: kmmv1beta1.DevicePluginContainerSpec{Image: "img:tag"},
			Volumes: []v1.Volume{
				{
					Name: "dev-vfio",
					VolumeSource: v1.VolumeSource{
						HostPath: &v1.HostPathVolumeSource{Path: "/dev/vfio"},
					},
				},
			},
		}
		Expect(validateDevicePluginVolumes(dp)).NotTo(HaveOccurred())
	})

	It("should accept hostPath volumes equal to /dev", func() {
		dp := &kmmv1beta1.DevicePluginSpec{
			Container: kmmv1beta1.DevicePluginContainerSpec{Image: "img:tag"},
			Volumes: []v1.Volume{
				{
					Name: "dev",
					VolumeSource: v1.VolumeSource{
						HostPath: &v1.HostPathVolumeSource{Path: "/dev"},
					},
				},
			},
		}
		Expect(validateDevicePluginVolumes(dp)).NotTo(HaveOccurred())
	})

	It("should accept hostPath volumes under /sys", func() {
		dp := &kmmv1beta1.DevicePluginSpec{
			Container: kmmv1beta1.DevicePluginContainerSpec{Image: "img:tag"},
			Volumes: []v1.Volume{
				{
					Name: "sys-class",
					VolumeSource: v1.VolumeSource{
						HostPath: &v1.HostPathVolumeSource{Path: "/sys/class/net"},
					},
				},
			},
		}
		Expect(validateDevicePluginVolumes(dp)).NotTo(HaveOccurred())
	})

	It("should accept hostPath volumes under /var", func() {
		dp := &kmmv1beta1.DevicePluginSpec{
			Container: kmmv1beta1.DevicePluginContainerSpec{Image: "img:tag"},
			Volumes: []v1.Volume{
				{
					Name: "var-lib",
					VolumeSource: v1.VolumeSource{
						HostPath: &v1.HostPathVolumeSource{Path: "/var/lib/kubelet/device-plugins"},
					},
				},
			},
		}
		Expect(validateDevicePluginVolumes(dp)).NotTo(HaveOccurred())
	})

	It("should accept hostPath volumes under /opt", func() {
		dp := &kmmv1beta1.DevicePluginSpec{
			Container: kmmv1beta1.DevicePluginContainerSpec{Image: "img:tag"},
			Volumes: []v1.Volume{
				{
					Name: "opt-lib",
					VolumeSource: v1.VolumeSource{
						HostPath: &v1.HostPathVolumeSource{Path: "/opt/lib/firmware"},
					},
				},
			},
		}
		Expect(validateDevicePluginVolumes(dp)).NotTo(HaveOccurred())
	})

	It("should reject hostPath volumes outside allowed paths", func() {
		dp := &kmmv1beta1.DevicePluginSpec{
			Container: kmmv1beta1.DevicePluginContainerSpec{Image: "img:tag"},
			Volumes: []v1.Volume{
				{
					Name: "root",
					VolumeSource: v1.VolumeSource{
						HostPath: &v1.HostPathVolumeSource{Path: "/"},
					},
				},
			},
		}
		Expect(validateDevicePluginVolumes(dp)).To(MatchError(ContainSubstring("not allowed")))
	})

	It("should reject hostPath volumes under /etc", func() {
		dp := &kmmv1beta1.DevicePluginSpec{
			Container: kmmv1beta1.DevicePluginContainerSpec{Image: "img:tag"},
			Volumes: []v1.Volume{
				{
					Name: "etc",
					VolumeSource: v1.VolumeSource{
						HostPath: &v1.HostPathVolumeSource{Path: "/etc/config"},
					},
				},
			},
		}
		Expect(validateDevicePluginVolumes(dp)).To(MatchError(ContainSubstring("not allowed")))
	})

	It("should reject hostPath with prefix trick like /devious", func() {
		dp := &kmmv1beta1.DevicePluginSpec{
			Container: kmmv1beta1.DevicePluginContainerSpec{Image: "img:tag"},
			Volumes: []v1.Volume{
				{
					Name: "tricky",
					VolumeSource: v1.VolumeSource{
						HostPath: &v1.HostPathVolumeSource{Path: "/devious"},
					},
				},
			},
		}
		Expect(validateDevicePluginVolumes(dp)).To(MatchError(ContainSubstring("not allowed")))
	})

	It("should reject hostPath with path traversal like /dev/../etc", func() {
		dp := &kmmv1beta1.DevicePluginSpec{
			Container: kmmv1beta1.DevicePluginContainerSpec{Image: "img:tag"},
			Volumes: []v1.Volume{
				{
					Name: "traversal",
					VolumeSource: v1.VolumeSource{
						HostPath: &v1.HostPathVolumeSource{Path: "/dev/../etc/shadow"},
					},
				},
			},
		}
		Expect(validateDevicePluginVolumes(dp)).To(MatchError(ContainSubstring("not allowed")))
	})

	It("should accept hostPath with redundant slashes under /sys", func() {
		dp := &kmmv1beta1.DevicePluginSpec{
			Container: kmmv1beta1.DevicePluginContainerSpec{Image: "img:tag"},
			Volumes: []v1.Volume{
				{
					Name: "sys-clean",
					VolumeSource: v1.VolumeSource{
						HostPath: &v1.HostPathVolumeSource{Path: "/sys//class//net"},
					},
				},
			},
		}
		Expect(validateDevicePluginVolumes(dp)).NotTo(HaveOccurred())
	})
})
