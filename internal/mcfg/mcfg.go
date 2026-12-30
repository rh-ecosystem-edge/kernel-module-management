package mcfg

import (
	"bytes"
	"context"
	"embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"
	"text/template"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	mcfgv1 "github.com/openshift/api/machineconfiguration/v1"
	apioperatorv1 "github.com/openshift/api/operator/v1"
	kmmv1beta1 "github.com/rh-ecosystem-edge/kernel-module-management/api/v1beta1"
	"github.com/rh-ecosystem-edge/kernel-module-management/internal/constants"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	InitramfsPoolName            = "kmm-initramfs"
	InitramfsMachineOSConfigName = "kmm-initramfs"
	InitramfsPullSecretName      = "kmm-initramfs-pull"
	MachineConfigOperatorNS      = "openshift-machine-config-operator"
	initramfsOSImage             = "image-registry.openshift-image-registry.svc:5000/" + MachineConfigOperatorNS + "/" + InitramfsMachineOSConfigName

	InitramfsNodeRoleLabel              = "node-role.kubernetes.io/initramfs"
	machineConfigRoleLabel              = "machineconfiguration.openshift.io/role"
	InitramfsModuleNamespaceAnnotation  = "kmm.sigs.x-k8s.io/initramfsmodule-namespace"
	InitramfsModuleNameAnnotation       = "kmm.sigs.x-k8s.io/initramfsmodule-name"
	InitramfsModuleUIDAnnotation        = "kmm.sigs.x-k8s.io/initramfsmodule-uid"
	MachineConfigCurrentImageAnnotation = "machineconfiguration.openshift.io/currentImage"

	kernelModuleImageFilepath = "/var/lib/image_file_day1.tar"
	workerConfigFilepath      = "/var/lib/kmm_day1_config.yaml"
	pullImageSystemdService   = "pull-kernel-module-image.service"
	replaceKmodSystemdService = "replace-kernel-module.service"
)

// IsInitramfsModuleOwner reports whether a cluster-scoped initramfs resource
// is stamped as belonging to irm. The UID is part of the stamp so a newly
// created resource with the same namespace and name cannot inherit an image
// recorded for an older CR instance.
func IsInitramfsModuleOwner(obj metav1.Object, irm *kmmv1beta1.InitramfsModule) bool {
	annotations := obj.GetAnnotations()
	return annotations != nil &&
		annotations[InitramfsModuleNamespaceAnnotation] == irm.Namespace &&
		annotations[InitramfsModuleNameAnnotation] == irm.Name &&
		annotations[InitramfsModuleUIDAnnotation] == string(irm.UID)
}

var (
	//go:embed scripts/pull-image.sh
	scriptPullImage string

	//go:embed scripts/replace-kernel-module.sh
	scriptReplaceKmod string

	//go:embed scripts/wait-for-dispatcher.sh
	scriptWaitForNetworkDispatcher string

	//go:embed templates
	templateFS embed.FS

	ignitionTemplate = template.Must(
		template.ParseFS(templateFS, "templates/ignition.gotmpl"),
	)

	initramfsContainerfileTemplate = template.Must(template.New("initramfs-containerfile.gotmpl").
					ParseFS(templateFS, "templates/initramfs-containerfile.gotmpl"))
)

// KmodPullSecret returns the credential used to pull the kmod image for an
// InitramfsModule. Explicit image repository credentials take precedence over
// the namespace's builder credential.
func KmodPullSecret(ctx context.Context, clnt client.Client, irm *kmmv1beta1.InitramfsModule) (*corev1.Secret, error) {
	if irm.Spec.ImageRepoSecret != nil && irm.Spec.ImageRepoSecret.Name != "" {
		secret := &corev1.Secret{}
		key := client.ObjectKey{Namespace: irm.Namespace, Name: irm.Spec.ImageRepoSecret.Name}
		if err := clnt.Get(ctx, key, secret); err != nil {
			return nil, fmt.Errorf("failed to get kmod pull secret %s/%s: %w", key.Namespace, key.Name, err)
		}
		return secret, nil
	}

	secretName, err := BuilderPullSecretName(ctx, clnt, irm.Namespace)
	if err != nil {
		return nil, err
	}
	secret := &corev1.Secret{}
	key := client.ObjectKey{Namespace: irm.Namespace, Name: secretName}
	if err := clnt.Get(ctx, key, secret); err != nil {
		return nil, fmt.Errorf("failed to get builder pull secret %s/%s: %w", key.Namespace, key.Name, err)
	}
	return secret, nil
}

// BuilderPullSecretName returns the builder ServiceAccount's dockercfg Secret.
func BuilderPullSecretName(ctx context.Context, clnt client.Client, namespace string) (string, error) {
	sa := &corev1.ServiceAccount{}
	key := client.ObjectKey{Namespace: namespace, Name: constants.OCPBuilderServiceAccountName}
	if err := clnt.Get(ctx, key, sa); err != nil {
		return "", fmt.Errorf("failed to get builder service account %s/%s: %w", key.Namespace, key.Name, err)
	}

	names := make([]string, 0, len(sa.ImagePullSecrets))
	for _, ref := range sa.ImagePullSecrets {
		if strings.HasPrefix(ref.Name, constants.BuilderDockercfgPrefix) {
			names = append(names, ref.Name)
		}
	}
	if len(names) == 0 {
		return "", fmt.Errorf("builder service account %s/%s has no %s image pull secret", key.Namespace, key.Name, constants.BuilderDockercfgPrefix)
	}
	sort.Strings(names)
	return names[0], nil
}

// MergeDockerConfigSecrets merges override's registry credentials over base's.
func MergeDockerConfigSecrets(base, override *corev1.Secret) ([]byte, error) {
	baseAuths, err := dockerConfigAuths(base)
	if err != nil {
		return nil, fmt.Errorf("failed to get base auth: %w", err)
	}
	overrideAuths, err := dockerConfigAuths(override)
	if err != nil {
		return nil, fmt.Errorf("failed to get override auth: %w", err)
	}
	for registry, auth := range overrideAuths {
		baseAuths[registry] = auth
	}
	return json.Marshal(struct {
		Auths map[string]json.RawMessage `json:"auths"`
	}{Auths: baseAuths})
}

func dockerConfigAuths(secret *corev1.Secret) (map[string]json.RawMessage, error) {
	if raw := secret.Data[corev1.DockerConfigJsonKey]; len(raw) > 0 {
		var config struct {
			Auths map[string]json.RawMessage `json:"auths"`
		}
		if err := json.Unmarshal(raw, &config); err != nil {
			return nil, fmt.Errorf("secret %s/%s has invalid %s data: %w", secret.Namespace, secret.Name, corev1.DockerConfigJsonKey, err)
		}
		if config.Auths == nil {
			return map[string]json.RawMessage{}, nil
		}
		return config.Auths, nil
	}

	if raw := secret.Data[corev1.DockerConfigKey]; len(raw) > 0 {
		var auths map[string]json.RawMessage
		if err := json.Unmarshal(raw, &auths); err != nil {
			return nil, fmt.Errorf("secret %s/%s has invalid %s data: %w", secret.Namespace, secret.Name, corev1.DockerConfigKey, err)
		}
		if auths == nil {
			return map[string]json.RawMessage{}, nil
		}
		return auths, nil
	}

	return nil, fmt.Errorf("secret %s/%s has no %s or %s data", secret.Namespace, secret.Name, corev1.DockerConfigJsonKey, corev1.DockerConfigKey)
}

//go:generate mockgen -source=mcfg.go -package=mcfg -destination=mock_mcfg.go

type MCFG interface {
	UpdateDisruptionPolicies(mc *apioperatorv1.MachineConfiguration, bmc *kmmv1beta1.BootModuleConfig)
	RemoveDisruptionPolicies(mc *apioperatorv1.MachineConfiguration, bmc *kmmv1beta1.BootModuleConfig, removeAll bool)
	UpdateMachineConfig(mc *mcfgv1.MachineConfig, bmc *kmmv1beta1.BootModuleConfig) error
	GenerateIgnition(kernelModuleImage, kernelModuleName, firmwareFilesPath, workerImage, servicePrefix string,
		inTreeModulesToRemove []string) ([]byte, string, error)
	UpdateInitramfsPool(pool *mcfgv1.MachineConfigPool, irm *kmmv1beta1.InitramfsModule)
	UpdateInitramfsMachineOSConfig(
		mosc *mcfgv1.MachineOSConfig,
		irm *kmmv1beta1.InitramfsModule,
		kernelModuleImage, kernelVersion, pullSecretName, pushSecretName string,
	) error
}

type mcfgImpl struct {
	currentWorkerImage string
}

func NewMCFG(currentWorkerImage string) MCFG {
	return &mcfgImpl{
		currentWorkerImage: currentWorkerImage,
	}
}

func (m *mcfgImpl) UpdateDisruptionPolicies(mc *apioperatorv1.MachineConfiguration, bmc *kmmv1beta1.BootModuleConfig) {
	addSystemdToDisruptionPolicies(mc, bmc.Spec.MachineConfigName+"-"+pullImageSystemdService)
	addSystemdToDisruptionPolicies(mc, bmc.Spec.MachineConfigName+"-"+replaceKmodSystemdService)
	addSystemdToDisruptionPolicies(mc, "crio-wipe.service")
	addFileToDisruptionPolicies(mc, "/usr/local/bin/replace-kernel-module.sh")
	addFileToDisruptionPolicies(mc, "/usr/local/bin/pull-kernel-module-image.sh")
	addFileToDisruptionPolicies(mc, "/usr/local/bin/wait-for-dispatcher.sh")
}

func (m *mcfgImpl) RemoveDisruptionPolicies(mc *apioperatorv1.MachineConfiguration, bmc *kmmv1beta1.BootModuleConfig, removeAll bool) {
	removeSystemdFromDisruptionPolicies(mc, bmc.Spec.MachineConfigName+"-"+pullImageSystemdService)
	removeSystemdFromDisruptionPolicies(mc, bmc.Spec.MachineConfigName+"-"+replaceKmodSystemdService)
	if removeAll {
		removeSystemdFromDisruptionPolicies(mc, "crio-wipe.service")
		removeFileFromDisruptionPolicies(mc, "/usr/local/bin/replace-kernel-module.sh")
		removeFileFromDisruptionPolicies(mc, "/usr/local/bin/pull-kernel-module-image.sh")
		removeFileFromDisruptionPolicies(mc, "/usr/local/bin/wait-for-dispatcher.sh")
	}
}

func (m *mcfgImpl) UpdateMachineConfig(mc *mcfgv1.MachineConfig, bmc *kmmv1beta1.BootModuleConfig) error {
	updateMachineConfigLabels(mc, bmc)
	return m.updateMachineConfigIgnition(mc, bmc)
}

func (m *mcfgImpl) GenerateIgnition(kernelModuleImage, kernelModuleName, firmwareFilesPath,
	workerImage, servicePrefix string, inTreeModulesToRemove []string) ([]byte, string, error) {
	if workerImage == "" {
		workerImage = m.currentWorkerImage
	}
	templateParams := map[string]any{
		"FirmwareFilesPath":                 firmwareFilesPath,
		"KernelModuleImage":                 kernelModuleImage,
		"KernelModule":                      kernelModuleName,
		"KernelModuleImageFilepath":         kernelModuleImageFilepath,
		"InTreeModulesToRemove":             inTreeModulesToRemove,
		"WorkerImage":                       workerImage,
		"WorkerConfigFilepath":              workerConfigFilepath,
		"ServicePrefix":                     servicePrefix,
		"PullKernelModuleSystemdService":    pullImageSystemdService,
		"ReplaceKernelModuleSystemdService": replaceKmodSystemdService,
		"ReplaceInTreeDriverContents":       base64.StdEncoding.EncodeToString([]byte(scriptReplaceKmod)),
		"PullKernelModuleContents":          base64.StdEncoding.EncodeToString([]byte(scriptPullImage)),
		"WaitForNetworkDispatcherContents":  base64.StdEncoding.EncodeToString([]byte(scriptWaitForNetworkDispatcher)),
	}

	var yamlIgnition bytes.Buffer

	if err := ignitionTemplate.Execute(&yamlIgnition, templateParams); err != nil {
		return nil, "", fmt.Errorf("could not render the ignition: %v", err)
	}

	var ignitionObj map[string]interface{}
	if err := yaml.Unmarshal(yamlIgnition.Bytes(), &ignitionObj); err != nil {
		return nil, "", fmt.Errorf("failed to unmarshal parsed ignition into yaml: %v", err)
	}

	jsonIgnition, err := json.Marshal(ignitionObj)
	if err != nil {
		return nil, "", fmt.Errorf("failed to marshal yaml ignition into json: %v", err)
	}

	return jsonIgnition, yamlIgnition.String(), nil
}

func (m *mcfgImpl) updateMachineConfigIgnition(mc *mcfgv1.MachineConfig, bmc *kmmv1beta1.BootModuleConfig) error {
	ignition, _, err := m.GenerateIgnition(bmc.Spec.KernelModuleImage, bmc.Spec.KernelModuleName,
		bmc.Spec.FirmwareFilesPath, bmc.Spec.WorkerImage, bmc.Spec.MachineConfigName, bmc.Spec.InTreeModulesToRemove)
	if err != nil {
		return fmt.Errorf("failed to update runtime BMC object %s: %v", bmc.Name, err)
	}
	mc.Spec.Config.Raw = ignition
	return nil
}

func addSystemdToDisruptionPolicies(mc *apioperatorv1.MachineConfiguration, systemdName string) {
	dpSystemdName := apioperatorv1.NodeDisruptionPolicyServiceName(systemdName)
	for _, unit := range mc.Spec.NodeDisruptionPolicy.Units {
		if unit.Name == dpSystemdName {
			return
		}
	}
	dpUnit := apioperatorv1.NodeDisruptionPolicySpecUnit{
		Name: dpSystemdName,
		Actions: []apioperatorv1.NodeDisruptionPolicySpecAction{
			{
				Type: apioperatorv1.NoneSpecAction,
			},
		},
	}
	mc.Spec.NodeDisruptionPolicy.Units = append(mc.Spec.NodeDisruptionPolicy.Units, dpUnit)
}

func removeSystemdFromDisruptionPolicies(mc *apioperatorv1.MachineConfiguration, systemdName string) {
	dpSystemdName := apioperatorv1.NodeDisruptionPolicyServiceName(systemdName)
	for i, unit := range mc.Spec.NodeDisruptionPolicy.Units {
		if unit.Name == dpSystemdName {
			mc.Spec.NodeDisruptionPolicy.Units = append(mc.Spec.NodeDisruptionPolicy.Units[:i], mc.Spec.NodeDisruptionPolicy.Units[i+1:]...)
			return
		}
	}
}

func addFileToDisruptionPolicies(mc *apioperatorv1.MachineConfiguration, filePath string) {
	for _, file := range mc.Spec.NodeDisruptionPolicy.Files {
		if file.Path == filePath {
			return
		}
	}

	dpFile := apioperatorv1.NodeDisruptionPolicySpecFile{
		Path: filePath,
		Actions: []apioperatorv1.NodeDisruptionPolicySpecAction{
			{
				Type: apioperatorv1.NoneSpecAction,
			},
		},
	}
	mc.Spec.NodeDisruptionPolicy.Files = append(mc.Spec.NodeDisruptionPolicy.Files, dpFile)
}

func removeFileFromDisruptionPolicies(mc *apioperatorv1.MachineConfiguration, filePath string) {
	for i, file := range mc.Spec.NodeDisruptionPolicy.Files {
		if file.Path == filePath {
			mc.Spec.NodeDisruptionPolicy.Files = append(mc.Spec.NodeDisruptionPolicy.Files[:i], mc.Spec.NodeDisruptionPolicy.Files[i+1:]...)
			return
		}
	}
}

func (m *mcfgImpl) UpdateInitramfsPool(pool *mcfgv1.MachineConfigPool, irm *kmmv1beta1.InitramfsModule) {
	setInitramfsStamp(pool, irm)
	unavailable := intstr.FromInt(1)
	pool.Spec.NodeSelector = &metav1.LabelSelector{
		MatchLabels: initramfsPoolNodeSelector(irm),
	}
	pool.Spec.MachineConfigSelector = &metav1.LabelSelector{
		MatchExpressions: []metav1.LabelSelectorRequirement{{
			Key:      machineConfigRoleLabel,
			Operator: metav1.LabelSelectorOpIn,
			Values:   []string{"worker", InitramfsPoolName},
		}},
	}
	pool.Spec.MaxUnavailable = &unavailable
}

func initramfsPoolNodeSelector(irm *kmmv1beta1.InitramfsModule) map[string]string {
	if len(irm.Spec.Selector) == 0 {
		return map[string]string{InitramfsNodeRoleLabel: ""}
	}
	return irm.Spec.Selector
}

func (m *mcfgImpl) UpdateInitramfsMachineOSConfig(
	mosc *mcfgv1.MachineOSConfig,
	irm *kmmv1beta1.InitramfsModule,
	kernelModuleImage, kernelVersion, pullSecretName, pushSecretName string,
) error {
	content, err := generateInitramfsContainerfile(irm, kernelModuleImage, kernelVersion)
	if err != nil {
		return err
	}

	setInitramfsStamp(mosc, irm)
	mosc.Spec.MachineConfigPool = mcfgv1.MachineConfigPoolReference{Name: InitramfsPoolName}
	mosc.Spec.ImageBuilder = mcfgv1.MachineOSImageBuilder{ImageBuilderType: mcfgv1.JobBuilder}
	mosc.Spec.RenderedImagePushSpec = mcfgv1.ImageTagFormat(initramfsOSImage + ":" + strings.ReplaceAll(kernelVersion, "+", "-"))
	mosc.Spec.Containerfile = []mcfgv1.MachineOSContainerfile{{
		ContainerfileArch: mcfgv1.NoArch,
		Content:           content,
	}}
	mosc.Spec.BaseImagePullSecret = &mcfgv1.ImageSecretObjectReference{Name: pullSecretName}
	mosc.Spec.RenderedImagePushSecret = mcfgv1.ImageSecretObjectReference{Name: pushSecretName}
	return nil
}

type initramfsContainerfileData struct {
	Image            string
	KernelVersion    string
	ModuleCopyArgs   string
	FirmwareCopyArgs string
	ModuleNames      []string
}

// The original kernel version can differ from the tag suffix after normalization.
func generateInitramfsContainerfile(irm *kmmv1beta1.InitramfsModule, kernelModuleImage, kernelVersion string) (string, error) {
	dirName := irm.Spec.DirName
	if dirName == "" {
		dirName = "/opt"
	}
	moduleCopyArgs, err := containerfileCopyArgs(path.Join(dirName, "lib/modules")+"/", "/tmp/kmm/modules/")
	if err != nil {
		return "", fmt.Errorf("could not encode module COPY arguments: %w", err)
	}

	names := make([]string, len(irm.Spec.ModuleNames))
	for i, name := range irm.Spec.ModuleNames {
		names[i] = strings.ReplaceAll(name, "-", "_")
	}
	slices.Sort(names)

	data := initramfsContainerfileData{
		Image:          kernelModuleImage,
		KernelVersion:  kernelVersion,
		ModuleCopyArgs: moduleCopyArgs,
		ModuleNames:    slices.Compact(names),
	}
	if firmwarePath := irm.Spec.FirmwarePath; firmwarePath != "" {
		source := strings.TrimSuffix(path.Clean(firmwarePath), "/") + "/"
		data.FirmwareCopyArgs, err = containerfileCopyArgs(source, "/tmp/kmm/firmware/")
		if err != nil {
			return "", fmt.Errorf("could not encode firmware COPY arguments: %w", err)
		}
	}
	var content bytes.Buffer
	if err := initramfsContainerfileTemplate.Execute(&content, data); err != nil {
		return "", fmt.Errorf("could not render the initramfs Containerfile: %w", err)
	}
	if utf8.RuneCount(content.Bytes()) > 4096 {
		return "", fmt.Errorf("initramfs Containerfile exceeds the 4096 character limit")
	}
	return content.String(), nil
}

func containerfileCopyArgs(source, destination string) (string, error) {
	args, err := json.Marshal([]string{source, destination})
	return string(args), err
}

func setInitramfsStamp(obj metav1.Object, irm *kmmv1beta1.InitramfsModule) {
	ann := obj.GetAnnotations()
	if ann == nil {
		ann = map[string]string{}
	}
	ann[InitramfsModuleNamespaceAnnotation] = irm.Namespace
	ann[InitramfsModuleNameAnnotation] = irm.Name
	ann[InitramfsModuleUIDAnnotation] = string(irm.UID)
	obj.SetAnnotations(ann)
}

func updateMachineConfigLabels(mc *mcfgv1.MachineConfig, bmc *kmmv1beta1.BootModuleConfig) {
	if bmc.Spec.MachineConfigPoolName != "" {
		if mc.Labels != nil {
			mc.Labels["machineconfiguration.openshift.io/role"] = bmc.Spec.MachineConfigPoolName
		} else {
			mc.Labels = map[string]string{"machineconfiguration.openshift.io/role": bmc.Spec.MachineConfigPoolName}
		}
	}
}
