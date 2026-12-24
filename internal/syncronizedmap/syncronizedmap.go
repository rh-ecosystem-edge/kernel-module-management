package syncronizedmap

import (
	"context"
	"fmt"
	"sync"

	mcfgv1 "github.com/openshift/api/machineconfiguration/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

//go:generate mockgen -source=syncronizedmap.go -package=syncronizedmap -destination=mock_syncronizedmap.go

type KernelOsDtkMapping interface {
	SetNodeInfo(kernelVersion, osImage string)
	SetImageStreamInfo(osImage, dtkImage string)
	GetImage(kernelVersion string) (string, error)
	KernelsForOS(osVersion string) []string
	InitramfsDTKTag(ctx context.Context, reader client.Reader) (string, error)
}

type kernelOsDtkMapping struct {
	kernelToOsMutex *sync.RWMutex
	osToDtkMutext   *sync.RWMutex
	kernelToOs      map[string]string
	osToDtk         map[string]string
}

func NewKernelOsDtkMapping() KernelOsDtkMapping {

	return &kernelOsDtkMapping{
		kernelToOsMutex: &sync.RWMutex{},
		osToDtkMutext:   &sync.RWMutex{},
		kernelToOs:      map[string]string{},
		osToDtk:         map[string]string{},
	}
}

func (skom *kernelOsDtkMapping) SetNodeInfo(kernelVersion, osImage string) {

	skom.kernelToOsMutex.Lock()
	defer skom.kernelToOsMutex.Unlock()

	skom.kernelToOs[kernelVersion] = osImage
}

func (skom *kernelOsDtkMapping) SetImageStreamInfo(osImage, dtkImage string) {

	skom.osToDtkMutext.Lock()
	defer skom.osToDtkMutext.Unlock()

	skom.osToDtk[osImage] = dtkImage
}

func (skom *kernelOsDtkMapping) KernelsForOS(osVersion string) []string {
	skom.kernelToOsMutex.RLock()
	defer skom.kernelToOsMutex.RUnlock()

	var kernels []string
	for kernel, osImage := range skom.kernelToOs {
		if osVersion == osImage {
			kernels = append(kernels, kernel)
		}
	}
	return kernels
}

func (skom *kernelOsDtkMapping) GetImage(kernelVersion string) (string, error) {

	skom.kernelToOsMutex.RLock()
	defer skom.kernelToOsMutex.RUnlock()

	osImage, ok := skom.kernelToOs[kernelVersion]
	if !ok {
		return "", fmt.Errorf("could not find kernel %s in kernel --> OS mapping", kernelVersion)
	}

	skom.osToDtkMutext.RLock()
	defer skom.osToDtkMutext.RUnlock()

	dtk, ok := skom.osToDtk[osImage]
	if !ok {
		return "", fmt.Errorf("could not find osImage %s in OS --> DTK mapping", osImage)
	}
	return dtk, nil
}

// InitramfsDTKTag selects the Driver Toolkit tag for the cluster's default
// OS stream. The initramfs pool inherits that stream from the cluster.
func (skom *kernelOsDtkMapping) InitramfsDTKTag(ctx context.Context, reader client.Reader) (string, error) {
	stream := &mcfgv1.OSImageStream{}
	if err := reader.Get(ctx, client.ObjectKey{Name: "cluster"}, stream); err != nil {
		if meta.IsNoMatchError(err) {
			// Older OpenShift releases only publish the default DTK under latest.
			return "latest", nil
		}
		return "", fmt.Errorf("get OSImageStream/cluster: %w", err)
	}

	switch name := stream.Status.DefaultStream; name {
	case "rhel-9":
		return "latest", nil
	case "rhel-10":
		return "latest-rhel-10", nil
	case "":
		return "", fmt.Errorf("OSImageStream/cluster status.defaultStream is empty")
	default:
		return "", fmt.Errorf("unsupported OSImageStream/cluster status.defaultStream %q", name)
	}
}
