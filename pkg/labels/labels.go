package labels

import (
	"github.com/rh-ecosystem-edge/kernel-module-management/internal/utils"
)

func GetKernelModuleReadyNodeLabel(namespace, moduleName string) string {
	return utils.GetKernelModuleReadyNodeLabel(namespace, moduleName)
}

func GetInitramfsModuleReadyNodeLabel(namespace, moduleName string) string {
	return utils.GetInitramfsModuleReadyNodeLabel(namespace, moduleName)
}

func GetDevicePluginNodeLabel(namespace, moduleName string) string {
	return utils.GetDevicePluginNodeLabel(namespace, moduleName)
}

func GetDRANodeLabel(namespace, moduleName string) string {
	return utils.GetDRANodeLabel(namespace, moduleName)
}

func GetModuleVersionLabelName(namespace, name string) string {
	return utils.GetModuleVersionLabelName(namespace, name)
}

func GetKernelModuleVersionReadyNodeLabel(namespace, moduleName string) string {
	return utils.GetKernelModuleVersionReadyNodeLabel(namespace, moduleName)
}
