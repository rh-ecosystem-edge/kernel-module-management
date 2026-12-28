package main

import (
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestIsMachineOSConfigSupported(t *testing.T) {
	tests := []struct {
		name      string
		mapper    meta.RESTMapper
		supported bool
	}{
		{
			name:   "not served",
			mapper: meta.NewDefaultRESTMapper(nil),
		},
		{
			name: "served",
			mapper: func() meta.RESTMapper {
				mapper := meta.NewDefaultRESTMapper(nil)
				mapper.AddSpecific(
					schema.GroupVersionKind{Group: "machineconfiguration.openshift.io", Version: "v1", Kind: "MachineOSConfig"},
					schema.GroupVersionResource{Group: "machineconfiguration.openshift.io", Version: "v1", Resource: "machineosconfigs"},
					schema.GroupVersionResource{Group: "machineconfiguration.openshift.io", Version: "v1", Resource: "machineosconfig"},
					meta.RESTScopeRoot,
				)
				return mapper
			}(),
			supported: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			supported, err := isMachineOSConfigSupported(tt.mapper)
			if err != nil {
				t.Fatalf("isMachineOSConfigSupported() error = %v", err)
			}
			if supported != tt.supported {
				t.Fatalf("isMachineOSConfigSupported() = %v, want %v", supported, tt.supported)
			}
		})
	}
}
