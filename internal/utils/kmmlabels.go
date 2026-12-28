package utils

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"

	"github.com/rh-ecosystem-edge/kernel-module-management/internal/constants"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/selection"
)

var reKernelModuleReadyLabel = regexp.MustCompile(`^kmm\.node\.kubernetes\.io/([a-zA-Z0-9-]+)\.([a-zA-Z0-9-\.]+)\.ready$`)
var reKernelModuleVersionReadyLabel = regexp.MustCompile(`^kmm\.node\.kubernetes\.io/([a-zA-Z0-9-]+)\.([a-zA-Z0-9-\.]+)\.version\.ready$`)
var reDeprecatedKernelModuleReadyLabel = regexp.MustCompile(`^kmm\.node\.kubernetes\.io/[a-zA-Z0-9-]+\.ready$`)

func GetModuleVersionLabelName(namespace, name string) string {
	return fmt.Sprintf("%s.%s.%s", constants.ModuleVersionLabelPrefix, namespace, name)
}

func GetWorkerPodVersionLabelName(namespace, name string) string {
	return fmt.Sprintf("%s.%s.%s", constants.WorkerPodVersionLabelPrefix, namespace, name)
}

func GetSchedulePodVersionLabelName(namespace, name string) string {
	return fmt.Sprintf("%s.%s.%s", constants.SchedulePodVersionLabelPrefix, namespace, name)
}

func GetNamespaceNameFromVersionLabel(label string) (string, string, error) {
	parts := strings.Split(label, ".")
	if len(parts) < 2 {
		return "", "", fmt.Errorf("label %s is in incorrect format", label)
	}
	return parts[len(parts)-2], parts[len(parts)-1], nil
}

func IsVersionLabel(label string) bool {
	return IsModuleVersionLabel(label) || IsWorkerPodVersionLabel(label) || IsSchedulePodVersionLabel(label)
}

func IsModuleVersionLabel(label string) bool {
	return strings.HasPrefix(label, constants.ModuleVersionLabelPrefix)
}

func IsWorkerPodVersionLabel(label string) bool {
	return strings.HasPrefix(label, constants.WorkerPodVersionLabelPrefix)
}

func IsSchedulePodVersionLabel(label string) bool {
	return strings.HasPrefix(label, constants.SchedulePodVersionLabelPrefix)
}

func GetNodesVersionLabels(nodeLabels map[string]string) map[string]string {
	versionLabels := map[string]string{}
	for label, labelValue := range nodeLabels {
		if IsVersionLabel(label) {
			versionLabels[label] = labelValue
		}
	}
	return versionLabels
}

func GetNodeWorkerPodVersionLabel(nodeLabels map[string]string, namespace, name string) (string, bool) {
	if nodeLabels == nil {
		return "", false
	}
	labelValue, ok := nodeLabels[GetWorkerPodVersionLabelName(namespace, name)]
	if !ok {
		return "", false
	}
	return labelValue, true
}

// maxLabelNameLength is the Kubernetes limit for the name segment of a label key.
const maxLabelNameLength = 63

// moduleLabelHash returns the full SHA-256 hex of "namespace.moduleName". It is
// the common source of the hashed label encodings used whenever the plain
// form of a label name would exceed the Kubernetes label name limit. Every
// caller derives the same encoding for the same inputs.
func moduleLabelHash(namespace, moduleName string) string {
	sum := sha256.Sum256([]byte(namespace + "." + moduleName))
	return hex.EncodeToString(sum[:])
}

// moduleHashSegments returns the two hex segments shared by the hashed forms
// of the kernel module readiness labels. Keeping the same split for the ready
// and version-ready labels lets the NMC label garbage collector map one onto
// the other without being able to reverse the hash.
func moduleHashSegments(namespace, moduleName string) (string, string) {
	hash := moduleLabelHash(namespace, moduleName)
	return hash[:20], hash[20:45]
}

// GetKernelModuleReadyNodeLabel returns the scheduling label set on nodes
// once the module is loaded. The plain <namespace>.<moduleName>.ready form is
// used whenever it fits the Kubernetes label name limit; longer combinations
// fall back to a stable two-segment SHA-256 hash so every caller derives the
// same label. The two dot-separated segments keep the label matching the
// readiness label regex, which the NMC label garbage collector relies on.
func GetKernelModuleReadyNodeLabel(namespace, moduleName string) string {
	name := fmt.Sprintf("%s.%s.ready", namespace, moduleName)
	if len(name) <= maxLabelNameLength {
		return "kmm.node.kubernetes.io/" + name
	}
	first, second := moduleHashSegments(namespace, moduleName)
	return "kmm.node.kubernetes.io/" + first + "." + second + ".ready"
}

// ModuleReadyLabelHashParts returns the two segments of the hashed form of the
// kernel module ready node label used when namespace and module name together
// exceed the label name limit.
func ModuleReadyLabelHashParts(namespace, moduleName string) (string, string) {
	return moduleHashSegments(namespace, moduleName)
}

// GetInitramfsModuleReadyNodeLabel returns the scheduling label set after a
// node has booted a successful InitramfsModule image. The plain
// initramfs.<namespace>.<name> form is used whenever it fits the Kubernetes
// label name limit; longer combinations fall back to a stable SHA-256 hash of
// namespace and module name, so every caller derives the same label for the
// same InitramfsModule.
func GetInitramfsModuleReadyNodeLabel(namespace, moduleName string) string {
	name := fmt.Sprintf("initramfs.%s.%s", namespace, moduleName)
	if len(name) <= maxLabelNameLength {
		return "kmm.node.kubernetes.io/" + name
	}
	const prefix = "initramfs."
	return "kmm.node.kubernetes.io/" + prefix + moduleLabelHash(namespace, moduleName)[:maxLabelNameLength-len(prefix)]
}

// GetKernelModuleVersionReadyNodeLabel returns the version label set on nodes
// once the module is loaded. The plain <namespace>.<moduleName>.version.ready
// form is used whenever it fits the Kubernetes label name limit; longer
// combinations fall back to a stable two-segment SHA-256 hash derived from
// namespace and module name, matching the segments of the hashed ready label.
func GetKernelModuleVersionReadyNodeLabel(namespace, moduleName string) string {
	name := fmt.Sprintf("%s.%s.version.ready", namespace, moduleName)
	if len(name) <= maxLabelNameLength {
		return "kmm.node.kubernetes.io/" + name
	}
	first, second := moduleHashSegments(namespace, moduleName)
	return "kmm.node.kubernetes.io/" + first + "." + second + ".version.ready"
}

func GetDevicePluginNodeLabel(namespace, moduleName string) string {
	return fmt.Sprintf("kmm.node.kubernetes.io/%s.%s.device-plugin-ready", namespace, moduleName)
}

func GetDRATargetNodeLabel(namespace, moduleName string) string {
	return fmt.Sprintf("kmm.node.kubernetes.io/%s.%s.dra-target", namespace, moduleName)
}

func GetDRANodeLabel(namespace, moduleName string) string {
	return fmt.Sprintf("kmm.node.kubernetes.io/%s.%s.dra-ready", namespace, moduleName)
}

func GetDevicePluginTargetNodeLabel(namespace, moduleName string) string {
	return fmt.Sprintf("kmm.node.kubernetes.io/%s.%s.device-plugin-target", namespace, moduleName)
}

func IsDeprecatedKernelModuleReadyNodeLabel(label string) bool {
	return reDeprecatedKernelModuleReadyLabel.MatchString(label)
}

func IsKernelModuleVersionReadyNodeLabel(label string) bool {
	return reKernelModuleVersionReadyLabel.MatchString(label)
}

func IsKernelModuleReadyNodeLabel(label string) (bool, string, string) {

	if IsDeprecatedKernelModuleReadyNodeLabel(label) {
		return false, "", ""
	}

	if IsKernelModuleVersionReadyNodeLabel(label) {
		return false, "", ""
	}

	matches := reKernelModuleReadyLabel.FindStringSubmatch(label)

	if len(matches) != 3 {
		return false, "", ""
	}

	return true, matches[1], matches[2]
}

func IsObjectSelectedByLabels(objectLabels map[string]string, selectorLabels map[string]string) (bool, error) {
	objectLabelsSet := labels.Set(objectLabels)
	sel := labels.NewSelector()

	for k, v := range selectorLabels {
		requirement, err := labels.NewRequirement(k, selection.Equals, []string{v})
		if err != nil {
			return false, fmt.Errorf("failed to create new label requirements: %v", err)
		}
		sel = sel.Add(*requirement)
	}

	return sel.Matches(objectLabelsSet), nil
}
