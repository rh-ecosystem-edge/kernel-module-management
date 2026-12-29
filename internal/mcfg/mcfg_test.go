package mcfg

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/google/go-cmp/cmp"
	mcfgv1 "github.com/openshift/api/machineconfiguration/v1"
	apioperatorv1 "github.com/openshift/api/operator/v1"
	kmmv1beta1 "github.com/rh-ecosystem-edge/kernel-module-management/api/v1beta1"
	"github.com/rh-ecosystem-edge/kernel-module-management/internal/constants"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

var _ = Describe("UpdateDisruptionPolicies", func() {
	It("checking the flow", func() {
		mc := &apioperatorv1.MachineConfiguration{}
		bmc := &kmmv1beta1.BootModuleConfig{
			Spec: kmmv1beta1.BootModuleConfigSpec{
				MachineConfigName: "test-name",
			},
		}
		mcfgAPI := NewMCFG("")
		mcfgAPI.UpdateDisruptionPolicies(mc, bmc)

		By("check the pull service")
		res := isUnitPresent(mc, "test-name-pull-kernel-module-image.service")
		Expect(res).To(BeTrue())

		By("check the replace service")
		res = isUnitPresent(mc, "test-name-replace-kernel-module.service")
		Expect(res).To(BeTrue())

		By("check the crio-wipe service")
		res = isUnitPresent(mc, "crio-wipe.service")
		Expect(res).To(BeTrue())

		By("replace-kernel-module.sh")
		res = isFilePresent(mc, "/usr/local/bin/replace-kernel-module.sh")
		Expect(res).To(BeTrue())

		By("pull-kernel-module-image.sh")
		res = isFilePresent(mc, "/usr/local/bin/pull-kernel-module-image.sh")
		Expect(res).To(BeTrue())

		By("wait-for-dispatcher.sh")
		res = isFilePresent(mc, "/usr/local/bin/wait-for-dispatcher.sh")
		Expect(res).To(BeTrue())
	})
})

var _ = Describe("RemoveDisruptionPolicies", func() {
	var (
		mc      *apioperatorv1.MachineConfiguration
		bmc     *kmmv1beta1.BootModuleConfig
		mcfgAPI MCFG
	)

	BeforeEach(func() {
		mc = &apioperatorv1.MachineConfiguration{
			Spec: apioperatorv1.MachineConfigurationSpec{},
		}
		bmc = &kmmv1beta1.BootModuleConfig{
			Spec: kmmv1beta1.BootModuleConfigSpec{
				MachineConfigName: "test-name",
			},
		}

		addUnitSpec(mc, "some unit 1")
		addUnitSpec(mc, "some unit 2")
		addUnitSpec(mc, "test-name-pull-kernel-module-image.service")
		addUnitSpec(mc, "test-name-replace-kernel-module.service")
		addUnitSpec(mc, "crio-wipe.service")
		addUnitSpec(mc, "some unit 3")
		addFileSpec(mc, "some file 1")
		addFileSpec(mc, "/usr/local/bin/replace-kernel-module.sh")
		addFileSpec(mc, "/usr/local/bin/pull-kernel-module-image.sh")
		addFileSpec(mc, "/usr/local/bin/wait-for-dispatcher.sh")
		addFileSpec(mc, "some file 2")
		addFileSpec(mc, "some file 3")

		mcfgAPI = NewMCFG("")
	})

	It("remove all", func() {
		mcfgAPI.RemoveDisruptionPolicies(mc, bmc, true)

		By("check the pull service")
		res := isUnitPresent(mc, "test-name-pull-kernel-module-image.service")
		Expect(res).To(BeFalse())

		By("check the replace service")
		res = isUnitPresent(mc, "test-name-replace-kernel-module.service")
		Expect(res).To(BeFalse())

		By("check the crio-wipe service")
		res = isUnitPresent(mc, "crio-wipe.service")
		Expect(res).To(BeFalse())

		By("replace-kernel-module.sh")
		res = isFilePresent(mc, "/usr/local/bin/replace-kernel-module.sh")
		Expect(res).To(BeFalse())

		By("pull-kernel-module-image.sh")
		res = isFilePresent(mc, "/usr/local/bin/pull-kernel-module-image.sh")
		Expect(res).To(BeFalse())

		By("wait-for-dispatcher.sh")
		res = isFilePresent(mc, "/usr/local/bin/wait-for-dispatcher.sh")
		Expect(res).To(BeFalse())

	})

	It("remove only current bmc", func() {
		mcfgAPI.RemoveDisruptionPolicies(mc, bmc, false)

		By("check the pull service")
		res := isUnitPresent(mc, "test-name-pull-kernel-module-image.service")
		Expect(res).To(BeFalse())

		By("check the replace service")
		res = isUnitPresent(mc, "test-name-replace-kernel-module.service")
		Expect(res).To(BeFalse())

		By("check the crio-wipe service")
		res = isUnitPresent(mc, "crio-wipe.service")
		Expect(res).To(BeTrue())

		By("replace-kernel-module.sh")
		res = isFilePresent(mc, "/usr/local/bin/replace-kernel-module.sh")
		Expect(res).To(BeTrue())

		By("pull-kernel-module-image.sh")
		res = isFilePresent(mc, "/usr/local/bin/pull-kernel-module-image.sh")
		Expect(res).To(BeTrue())

		By("wait-for-dispatcher.sh")
		res = isFilePresent(mc, "/usr/local/bin/wait-for-dispatcher.sh")
		Expect(res).To(BeTrue())
	})
})

var _ = Describe("UpdateMachineConfig", func() {
	It("adding labels", func() {
		mc := &mcfgv1.MachineConfig{}
		bmc := &kmmv1beta1.BootModuleConfig{
			Spec: kmmv1beta1.BootModuleConfigSpec{
				MachineConfigPoolName: "test-pool-name",
			},
		}

		By("machine config labels are empty")
		mcfgAPI := NewMCFG("")
		err := mcfgAPI.UpdateMachineConfig(mc, bmc)
		Expect(err).To(BeNil())
		expectedLabels := map[string]string{"machineconfiguration.openshift.io/role": "test-pool-name"}
		Expect(mc.GetLabels()).To(Equal(expectedLabels))

		By("machine config labels are not empty")
		mc.SetLabels(map[string]string{"some label": "some value"})
		err = mcfgAPI.UpdateMachineConfig(mc, bmc)
		Expect(err).To(BeNil())
		expectedLabels = map[string]string{"machineconfiguration.openshift.io/role": "test-pool-name", "some label": "some value"}
		Expect(mc.GetLabels()).To(Equal(expectedLabels))

		By("machine config labels are not empty and machine pool label is set")
		mc.SetLabels(map[string]string{"some label": "some value", "machineconfiguration.openshift.io/role": "test-pool-name"})
		err = mcfgAPI.UpdateMachineConfig(mc, bmc)
		Expect(err).To(BeNil())
		expectedLabels = map[string]string{"machineconfiguration.openshift.io/role": "test-pool-name", "some label": "some value"}
		Expect(mc.GetLabels()).To(Equal(expectedLabels))
	})

})

var _ = Describe("GenerateIgnition", func() {
	const (
		name              = "name"
		mcpRef            = "mcpRef"
		kernelModuleName  = "testKernelModuleName"
		firmwareFilesPath = "/opt/lib/test/firmware"
		imageName         = "quay.io/project/repo:some-tag12"
		workerImage       = "some-worker-image"
	)

	// unit performs verification of the MC output vs the manually created
	// machineconfig-test.yaml. This yaml is created by manually running bas64
	// encoding on testdata/pull-image-test.sh and testdata/replace-kernel-module-test.sh
	// and setting the values into the testdata/machineconfig-test.yaml
	It("verify correct ignition output", func() {
		mcfgAPI := NewMCFG("")

		_, yamlRes, err := mcfgAPI.GenerateIgnition(imageName, kernelModuleName, firmwareFilesPath, workerImage, "test-mc",
			[]string{"it1", "it2"})

		Expect(err).ToNot(HaveOccurred())
		expectedRes, err := os.ReadFile("testdata/ignition-test.yaml")
		Expect(err).ToNot(HaveOccurred())

		if string(expectedRes) != yamlRes {
			fmt.Printf("<%s>\n", yamlRes)
			fmt.Printf("<%s>\n", expectedRes)
		}
		Expect(string(yamlRes)).To(Equal(string(expectedRes)))
	})

	It("verify the usage of the default worker image", func() {
		mcfgAPI := NewMCFG(workerImage)

		_, yamlRes, err := mcfgAPI.GenerateIgnition(imageName, kernelModuleName, firmwareFilesPath, "", "test-mc",
			[]string{"it1", "it2"})

		Expect(err).ToNot(HaveOccurred())
		expectedRes, err := os.ReadFile("testdata/ignition-test.yaml")
		Expect(err).ToNot(HaveOccurred())

		if string(expectedRes) != yamlRes {
			fmt.Printf("<%s>\n", yamlRes)
			fmt.Printf("<%s>\n", expectedRes)
		}
		Expect(string(yamlRes)).To(Equal(string(expectedRes)))
	})
})

const (
	initramfsTestBase   = "quay.io/yshnaidm/simple-kmod:dracut-v2"
	initramfsTestKernel = "5.14.0-687.66.1.el9_8.x86_64"
	initramfsTestImage  = initramfsTestBase + "-" + initramfsTestKernel
)

var _ = Describe("generateInitramfsContainerfile", func() {
	var irm *kmmv1beta1.InitramfsModule

	BeforeEach(func() {
		irm = &kmmv1beta1.InitramfsModule{Spec: kmmv1beta1.InitramfsModuleSpec{
			ContainerImage: initramfsTestBase,
			ModuleNames:    []string{"simple_kmod"},
		}}
	})

	It("uses the complete kmod image and the MCO RHCOS final stage", func() {
		content, err := generateInitramfsContainerfile(irm, initramfsTestImage, initramfsTestKernel)
		Expect(err).NotTo(HaveOccurred())
		Expect(content).To(HavePrefix("FROM " + initramfsTestImage + " AS kmod\nFROM configs AS final\n"))
		Expect(content).To(ContainSubstring(`COPY --from=kmod ["/opt/lib/modules/","/tmp/kmm/modules/"]`))
		Expect(content).NotTo(ContainSubstring("/tmp/kmm/firmware"))
	})

	It("stages modules and optional firmware from custom image paths", func() {
		irm.Spec.DirName = "/usr/local/kmod drivers/"
		irm.Spec.FirmwarePath = "/opt/firmware/"
		content, err := generateInitramfsContainerfile(irm, initramfsTestImage, initramfsTestKernel)
		Expect(err).NotTo(HaveOccurred())
		Expect(content).To(ContainSubstring(`COPY --from=kmod ["/usr/local/kmod drivers/lib/modules/","/tmp/kmm/modules/"]`))
		Expect(content).To(ContainSubstring(`COPY --from=kmod ["/opt/firmware/","/tmp/kmm/firmware/"]`))
	})

	DescribeTable("renders the full source image and its kernel version",
		func(base, image string) {
			irm.Spec.ContainerImage = base
			content, err := generateInitramfsContainerfile(irm, image, initramfsTestKernel)
			Expect(err).NotTo(HaveOccurred())
			Expect(content).To(HavePrefix("FROM " + image + " AS kmod\n"))
			Expect(content).To(ContainSubstring("kv='" + initramfsTestKernel + "'"))
		},
		Entry("with a registry port", "registry.example:5000/team/kmod:build-v2-123", "registry.example:5000/team/kmod:build-v2-123-"+initramfsTestKernel),
	)

	It("renders the same Containerfile for either order of module names", func() {
		irm.Spec.ModuleNames = []string{"z_mod", "a_mod"}
		content, err := generateInitramfsContainerfile(irm, initramfsTestImage, initramfsTestKernel)
		Expect(err).NotTo(HaveOccurred())
		irm.Spec.ModuleNames = []string{"a_mod", "z_mod"}
		again, err := generateInitramfsContainerfile(irm, initramfsTestImage, initramfsTestKernel)
		Expect(err).NotTo(HaveOccurred())
		Expect(again).To(Equal(content))
	})

	It("configures dracut to load the requested modules early with force_drivers", func() {
		irm.Spec.ModuleNames = []string{"simple-kmod", "extra_driver"}
		content, err := generateInitramfsContainerfile(irm, initramfsTestImage, initramfsTestKernel)
		Expect(err).NotTo(HaveOccurred())
		Expect(content).To(ContainSubstring(`printf '%s\n' 'extra_driver' 'simple_kmod' > /tmp/kmm/names`))
		Expect(content).To(ContainSubstring(`printf 'force_drivers+=" %s"\n' "$drivers" > /usr/lib/dracut/dracut.conf.d/99-kmm-initramfs.conf`))
		Expect(content).NotTo(ContainSubstring("add_drivers"))
		Expect(content).NotTo(ContainSubstring("omit_drivers"))
	})

	It("rebuilds the RHCOS boot initramfs for the selected kernel before the OSTree commit", func() {
		content, err := generateInitramfsContainerfile(irm, initramfsTestImage, initramfsTestKernel)
		Expect(err).NotTo(HaveOccurred())
		Expect(content).To(ContainSubstring(`dracut --force --no-hostonly --tmpdir /tmp --kver "$kv" "/usr/lib/modules/$kv/initramfs.img"`))
		Expect(strings.TrimSpace(content)).To(HaveSuffix("ostree container commit"))
		Expect(content).NotTo(ContainSubstring("uname"))
	})

	It("accepts 4096 characters and rejects content exceeding that API limit", func() {
		irm.Spec.DirName = "/a"
		content, err := generateInitramfsContainerfile(irm, initramfsTestImage, initramfsTestKernel)
		Expect(err).NotTo(HaveOccurred())
		irm.Spec.DirName += strings.Repeat("a", 4096-utf8.RuneCountInString(content))
		content, err = generateInitramfsContainerfile(irm, initramfsTestImage, initramfsTestKernel)
		Expect(err).NotTo(HaveOccurred())
		Expect(utf8.RuneCountInString(content)).To(Equal(4096))
		irm.Spec.DirName += "a"
		content, err = generateInitramfsContainerfile(irm, initramfsTestImage, initramfsTestKernel)
		Expect(err).To(MatchError(ContainSubstring("4096")))
		Expect(content).To(BeEmpty())
	})
})

var _ = Describe("initramfs pool and MachineOSConfig", func() {
	const (
		pullSecretName = "base-pull-secret"
		pushSecretName = "rendered-push-secret"
		osImage        = "image-registry.openshift-image-registry.svc:5000/openshift-machine-config-operator/kmm-initramfs:"
	)
	var (
		mcfgAPI MCFG
		irm     *kmmv1beta1.InitramfsModule
	)

	BeforeEach(func() {
		mcfgAPI = NewMCFG("")
		irm = &kmmv1beta1.InitramfsModule{
			ObjectMeta: metav1.ObjectMeta{Name: "nic", Namespace: "ns", UID: types.UID("cr-uid")},
			Spec: kmmv1beta1.InitramfsModuleSpec{
				ContainerImage: initramfsTestBase,
				ModuleNames:    []string{"simple_kmod"},
			},
		}
	})

	It("sets the pool selector, maxUnavailable, and stamp annotations", func() {
		pool := &mcfgv1.MachineConfigPool{
			ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{"keep": "yes"}},
		}

		mcfgAPI.UpdateInitramfsPool(pool, irm)

		Expect(pool.Annotations).To(Equal(map[string]string{
			"keep":                             "yes",
			InitramfsModuleNamespaceAnnotation: irm.Namespace,
			InitramfsModuleNameAnnotation:      irm.Name,
			InitramfsModuleUIDAnnotation:       string(irm.UID),
		}))
		Expect(pool.Spec.NodeSelector).To(Equal(&metav1.LabelSelector{
			MatchLabels: map[string]string{InitramfsNodeRoleLabel: ""},
		}))
		Expect(pool.Spec.MachineConfigSelector).To(Equal(&metav1.LabelSelector{
			MatchExpressions: []metav1.LabelSelectorRequirement{{
				Key:      machineConfigRoleLabel,
				Operator: metav1.LabelSelectorOpIn,
				Values:   []string{"worker", InitramfsPoolName},
			}},
		}))
		Expect(pool.Spec.MaxUnavailable).To(Equal(ptrTo(intstr.FromInt(1))))
	})

	It("targets the initramfs role label when the selector map is empty", func() {
		irm.Spec.Selector = map[string]string{}
		pool := &mcfgv1.MachineConfigPool{}

		mcfgAPI.UpdateInitramfsPool(pool, irm)

		Expect(pool.Spec.NodeSelector.MatchLabels).To(Equal(map[string]string{InitramfsNodeRoleLabel: ""}))
	})

	It("uses the InitramfsModule selector as the pool node selector", func() {
		irm.Spec.Selector = map[string]string{"kmm-test": "initramfs", "zone": "a"}
		pool := &mcfgv1.MachineConfigPool{}

		mcfgAPI.UpdateInitramfsPool(pool, irm)

		Expect(pool.Spec.NodeSelector.MatchLabels).To(Equal(irm.Spec.Selector))
	})

	It("configures the pool, Job builder, and OS image with a normalized kernel tag", func() {
		mosc := &mcfgv1.MachineOSConfig{}
		image := initramfsTestImage + "-rt"
		kernelVersion := initramfsTestKernel + "+rt"

		Expect(mcfgAPI.UpdateInitramfsMachineOSConfig(mosc, irm, image, kernelVersion, pullSecretName, pushSecretName)).To(Succeed())

		Expect(mosc.Annotations).To(Equal(map[string]string{
			InitramfsModuleNamespaceAnnotation: irm.Namespace,
			InitramfsModuleNameAnnotation:      irm.Name,
			InitramfsModuleUIDAnnotation:       string(irm.UID),
		}))
		Expect(mosc.Spec.MachineConfigPool.Name).To(Equal(InitramfsPoolName))
		Expect(mosc.Spec.ImageBuilder.ImageBuilderType).To(Equal(mcfgv1.JobBuilder))
		Expect(mosc.Spec.RenderedImagePushSpec).To(Equal(mcfgv1.ImageTagFormat(osImage + initramfsTestKernel + "-rt")))
		Expect(mosc.Spec.Containerfile).To(HaveLen(1))
		Expect(mosc.Spec.Containerfile[0].ContainerfileArch).To(Equal(mcfgv1.NoArch))
		Expect(mosc.Spec.Containerfile[0].Content).To(HavePrefix("FROM " + image + " AS kmod\n"))
		Expect(mosc.Spec.Containerfile[0].Content).To(ContainSubstring("kv='" + kernelVersion + "'"))
		Expect(mosc.Spec.BaseImagePullSecret).To(Equal(&mcfgv1.ImageSecretObjectReference{Name: pullSecretName}))
		Expect(mosc.Spec.RenderedImagePushSecret).To(Equal(mcfgv1.ImageSecretObjectReference{Name: pushSecretName}))
	})

	It("keeps the OS image tag when the kmod tag changes for the same kernel", func() {
		mosc := &mcfgv1.MachineOSConfig{}
		Expect(mcfgAPI.UpdateInitramfsMachineOSConfig(mosc, irm, initramfsTestImage, initramfsTestKernel, pullSecretName, pushSecretName)).To(Succeed())
		pushSpec := mosc.Spec.RenderedImagePushSpec
		newImage := "quay.io/yshnaidm/simple-kmod:dracut-v3-" + initramfsTestKernel
		Expect(mcfgAPI.UpdateInitramfsMachineOSConfig(mosc, irm, newImage, initramfsTestKernel, pullSecretName, pushSecretName)).To(Succeed())

		Expect(mosc.Spec.Containerfile[0].Content).To(HavePrefix("FROM " + newImage + " AS kmod\n"))
		Expect(mosc.Spec.RenderedImagePushSpec).To(Equal(pushSpec))
	})

	It("updates the MachineOSConfig idempotently and preserves unrelated metadata", func() {
		mosc := &mcfgv1.MachineOSConfig{
			ObjectMeta: metav1.ObjectMeta{
				Labels:      map[string]string{"keep": "yes"},
				Annotations: map[string]string{"keep": "yes"},
			},
			Spec: mcfgv1.MachineOSConfigSpec{
				MachineConfigPool:       mcfgv1.MachineConfigPoolReference{Name: "previous-pool"},
				RenderedImagePushSpec:   "registry.example.com/os:existing",
				Containerfile:           []mcfgv1.MachineOSContainerfile{{Content: "FROM configs AS final"}},
				BaseImagePullSecret:     &mcfgv1.ImageSecretObjectReference{Name: "previous-pull-secret"},
				RenderedImagePushSecret: mcfgv1.ImageSecretObjectReference{Name: "previous-push-secret"},
			},
		}
		expected := mosc.DeepCopy()
		expected.Annotations[InitramfsModuleNamespaceAnnotation] = irm.Namespace
		expected.Annotations[InitramfsModuleNameAnnotation] = irm.Name
		expected.Annotations[InitramfsModuleUIDAnnotation] = string(irm.UID)
		expected.Spec.MachineConfigPool = mcfgv1.MachineConfigPoolReference{Name: InitramfsPoolName}
		expected.Spec.ImageBuilder = mcfgv1.MachineOSImageBuilder{ImageBuilderType: mcfgv1.JobBuilder}
		expected.Spec.RenderedImagePushSpec = mcfgv1.ImageTagFormat(osImage + initramfsTestKernel)
		content, err := generateInitramfsContainerfile(irm, initramfsTestImage, initramfsTestKernel)
		Expect(err).NotTo(HaveOccurred())
		expected.Spec.Containerfile = []mcfgv1.MachineOSContainerfile{{ContainerfileArch: mcfgv1.NoArch, Content: content}}
		expected.Spec.BaseImagePullSecret = &mcfgv1.ImageSecretObjectReference{Name: pullSecretName}
		expected.Spec.RenderedImagePushSecret = mcfgv1.ImageSecretObjectReference{Name: pushSecretName}

		Expect(mcfgAPI.UpdateInitramfsMachineOSConfig(mosc, irm, initramfsTestImage, initramfsTestKernel, pullSecretName, pushSecretName)).To(Succeed())
		Expect(mosc).To(Equal(expected))
		Expect(mcfgAPI.UpdateInitramfsMachineOSConfig(mosc, irm, initramfsTestImage, initramfsTestKernel, pullSecretName, pushSecretName)).To(Succeed())
		Expect(mosc).To(Equal(expected))
	})

	It("returns the rendering error without modifying the MachineOSConfig", func() {
		irm.Spec.DirName = "/" + strings.Repeat("a", 4096)
		mosc := &mcfgv1.MachineOSConfig{
			ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{
				InitramfsModuleNameAnnotation: "previous-module",
			}},
			Spec: mcfgv1.MachineOSConfigSpec{
				Containerfile:           []mcfgv1.MachineOSContainerfile{{ContainerfileArch: mcfgv1.NoArch, Content: "FROM configs AS final"}},
				BaseImagePullSecret:     &mcfgv1.ImageSecretObjectReference{Name: "previous-pull-secret"},
				RenderedImagePushSecret: mcfgv1.ImageSecretObjectReference{Name: "previous-push-secret"},
			},
		}
		expected := mosc.DeepCopy()

		Expect(mcfgAPI.UpdateInitramfsMachineOSConfig(mosc, irm, initramfsTestImage, initramfsTestKernel, pullSecretName, pushSecretName)).To(MatchError(ContainSubstring("4096")))
		Expect(mosc).To(Equal(expected))
	})
})

var _ = Describe("initramfs pull secrets", func() {
	It("merges docker config json and lets the kmod credentials override the cluster credentials", func() {
		base := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: "openshift-config", Name: "pull-secret"},
			Data:       map[string][]byte{corev1.DockerConfigJsonKey: []byte(`{"auths":{"registry.example.com":{"auth":"global"},"quay.io":{"auth":"quay"}}}`)},
		}
		override := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: "modules", Name: "builder-dockercfg-abc"},
			Data:       map[string][]byte{corev1.DockerConfigKey: []byte(`{"registry.example.com":{"auth":"kmod"},"internal.registry":{"auth":"internal"}}`)},
		}

		merged, err := MergeDockerConfigSecrets(base, override)

		Expect(err).NotTo(HaveOccurred())
		var config struct {
			Auths map[string]map[string]string `json:"auths"`
		}
		Expect(json.Unmarshal(merged, &config)).To(Succeed())
		Expect(config.Auths).To(HaveKeyWithValue("registry.example.com", map[string]string{"auth": "kmod"}))
		Expect(config.Auths).To(HaveKeyWithValue("quay.io", map[string]string{"auth": "quay"}))
		Expect(config.Auths).To(HaveKeyWithValue("internal.registry", map[string]string{"auth": "internal"}))
	})

	It("rejects a secret without docker configuration data", func() {
		_, err := MergeDockerConfigSecrets(
			&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "modules", Name: "missing"}},
			&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "modules", Name: "override"}},
		)

		Expect(err).To(MatchError(ContainSubstring("modules/missing")))
	})

	It("uses the namespace builder credential when no image repository secret is set", func() {
		irm := &kmmv1beta1.InitramfsModule{ObjectMeta: metav1.ObjectMeta{Name: "nic", Namespace: "modules"}}
		builderName := constants.BuilderDockercfgPrefix + "abc"
		builder := &corev1.ServiceAccount{
			ObjectMeta:       metav1.ObjectMeta{Namespace: irm.Namespace, Name: constants.OCPBuilderServiceAccountName},
			ImagePullSecrets: []corev1.LocalObjectReference{{Name: builderName}},
		}
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: irm.Namespace, Name: builderName},
			Data:       map[string][]byte{corev1.DockerConfigKey: []byte(`{"registry.example.com":{"auth":"builder"}}`)},
		}
		clnt := fake.NewClientBuilder().WithScheme(scheme).WithObjects(builder, secret).Build()

		got, err := KmodPullSecret(context.Background(), clnt, irm)

		Expect(err).NotTo(HaveOccurred())
		Expect(got.Name).To(Equal(builderName))
	})
})

var _ = Describe("imageUsesInternalRegistry", func() {
	DescribeTable("classifies the image host",
		func(containerImage string, internal bool) {
			Expect(imageUsesInternalRegistry(containerImage)).To(Equal(internal))
		},
		Entry("service host with port", "image-registry.openshift-image-registry.svc:5000/ns/nic:v1", true),
		Entry("service host without port", "image-registry.openshift-image-registry.svc/ns/nic:v1", true),
		Entry("cluster-local host with port", "image-registry.openshift-image-registry.svc.cluster.local:5000/ns/nic:v1-5.14.0", true),
		Entry("cluster-local host without port", "image-registry.openshift-image-registry.svc.cluster.local/ns/nic:v1", true),
		Entry("external registry", "registry.example.com/kmods/nic:v1", false),
		Entry("quay", "quay.io/org/nic:tag", false),
		Entry("internal host only in the path", "registry.example.com/image-registry.openshift-image-registry.svc/nic:v1", false),
		Entry("no registry slash", "nic:v1", false),
		Entry("empty", "", false),
	)
})

func ptrTo[T any](v T) *T {
	return &v
}

const (
	internalRegistryHost        = "image-registry.openshift-image-registry.svc"
	internalRegistryHostCluster = "image-registry.openshift-image-registry.svc.cluster.local"
)

func imageUsesInternalRegistry(containerImage string) bool {
	slash := strings.Index(containerImage, "/")
	if slash <= 0 {
		return false
	}
	host := containerImage[:slash]
	if name, _, ok := strings.Cut(host, ":"); ok {
		host = name
	}
	return host == internalRegistryHost || host == internalRegistryHostCluster
}

func isUnitPresent(mc *apioperatorv1.MachineConfiguration, unitName string /*apioperatorv1.NodeDisruptionPolicySpecUnit*/) bool {
	expectedUnit := apioperatorv1.NodeDisruptionPolicySpecUnit{
		Name: apioperatorv1.NodeDisruptionPolicyServiceName(unitName),
		Actions: []apioperatorv1.NodeDisruptionPolicySpecAction{
			{
				Type: apioperatorv1.NoneSpecAction,
			},
		},
	}
	for _, unit := range mc.Spec.NodeDisruptionPolicy.Units {
		if cmp.Equal(unit, expectedUnit) {
			return true
		}
	}
	return false
}

func isFilePresent(mc *apioperatorv1.MachineConfiguration, filePath string /*apioperatorv1.NodeDisruptionPolicySpecFile*/) bool {
	expectedFile := apioperatorv1.NodeDisruptionPolicySpecFile{
		Path: filePath,
		Actions: []apioperatorv1.NodeDisruptionPolicySpecAction{
			{
				Type: apioperatorv1.NoneSpecAction,
			},
		},
	}
	for _, file := range mc.Spec.NodeDisruptionPolicy.Files {
		if cmp.Equal(file, expectedFile) {
			return true
		}
	}
	return false
}

func addUnitSpec(mc *apioperatorv1.MachineConfiguration, unitName string) {
	unitSpec := apioperatorv1.NodeDisruptionPolicySpecUnit{
		Name: apioperatorv1.NodeDisruptionPolicyServiceName(unitName),
		Actions: []apioperatorv1.NodeDisruptionPolicySpecAction{
			{
				Type: apioperatorv1.NoneSpecAction,
			},
		},
	}
	mc.Spec.NodeDisruptionPolicy.Units = append(mc.Spec.NodeDisruptionPolicy.Units, unitSpec)

}

func addFileSpec(mc *apioperatorv1.MachineConfiguration, filePath string) {
	fileSpec := apioperatorv1.NodeDisruptionPolicySpecFile{
		Path: filePath,
		Actions: []apioperatorv1.NodeDisruptionPolicySpecAction{
			{
				Type: apioperatorv1.NoneSpecAction,
			},
		},
	}
	mc.Spec.NodeDisruptionPolicy.Files = append(mc.Spec.NodeDisruptionPolicy.Files, fileSpec)
}
