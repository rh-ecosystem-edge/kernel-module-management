package filter

import (
	"context"
	"errors"
	"time"

	"github.com/go-logr/logr"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	imagev1 "github.com/openshift/api/image/v1"
	mcfgv1 "github.com/openshift/api/machineconfiguration/v1"
	"go.uber.org/mock/gomock"
	appsv1 "k8s.io/api/apps/v1"
	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	clusterv1 "open-cluster-management.io/api/cluster/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	buildv1 "github.com/openshift/api/build/v1"
	hubv1beta1 "github.com/rh-ecosystem-edge/kernel-module-management/api-hub/v1beta1"
	kmmv1beta1 "github.com/rh-ecosystem-edge/kernel-module-management/api/v1beta1"
	mockClient "github.com/rh-ecosystem-edge/kernel-module-management/internal/client"
	"github.com/rh-ecosystem-edge/kernel-module-management/internal/constants"
	"github.com/rh-ecosystem-edge/kernel-module-management/internal/nmc"
)

var (
	mockCtrl  *gomock.Controller
	clnt      *mockClient.MockClient
	nmcHelper *nmc.MockHelper
	f         *Filter
)

var _ = Describe("HasLabel", func() {
	const label = "test-label"

	dsWithEmptyLabel := &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{
			Labels: map[string]string{label: ""},
		},
	}

	dsWithLabel := &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{
			Labels: map[string]string{label: "some-module"},
		},
	}

	DescribeTable("Should return the expected value",
		func(obj client.Object, expected bool) {
			Expect(
				HasLabel(label).Delete(event.DeleteEvent{Object: obj}),
			).To(
				Equal(expected),
			)
		},
		Entry("label not set", &appsv1.DaemonSet{}, false),
		Entry("label set to empty value", dsWithEmptyLabel, false),
		Entry("label set to a concrete value", dsWithLabel, true),
	)
})

var _ = Describe("skipDeletions", func() {
	It("should return false for delete events", func() {
		Expect(
			skipDeletions.Delete(event.DeleteEvent{}),
		).To(
			BeFalse(),
		)
	})
})

var _ = Describe("skipCreations", func() {
	It("should return false for create events", func() {
		Expect(
			skipCreations.Create(event.CreateEvent{}),
		).To(
			BeFalse(),
		)
	})
})

var _ = Describe("filterRelevantNodeUpdates", func() {

	It("should return false if there's no relevant change", func() {
		oldNode := v1.Node{
			ObjectMeta: metav1.ObjectMeta{
				Labels: map[string]string{"node-role.kubernetes.io/worker": "true"},
			},
			Spec: v1.NodeSpec{
				Unschedulable: false,
			},
			Status: v1.NodeStatus{
				NodeInfo: v1.NodeSystemInfo{
					KernelVersion: "v1",
				},
				Conditions: []v1.NodeCondition{
					{
						Type:   v1.NodeReady,
						Status: v1.ConditionTrue,
					},
				},
			},
		}

		// New node with just a heartbeat difference (which is ignored now)
		newNode := oldNode.DeepCopy()
		newNode.Status.Conditions[0].LastHeartbeatTime = metav1.NewTime(time.Now())

		res := filterRelevantNodeUpdates().Update(event.UpdateEvent{ObjectOld: &oldNode, ObjectNew: newNode})
		Expect(res).To(BeFalse())
	})

	It("should return true if spec changed", func() {
		oldNode := v1.Node{}
		newNode := v1.Node{
			Spec: v1.NodeSpec{
				Unschedulable: true,
			},
		}

		res := filterRelevantNodeUpdates().Update(event.UpdateEvent{ObjectOld: &oldNode, ObjectNew: &newNode})
		Expect(res).To(BeTrue())
	})

	It("should return true if labels changed", func() {
		oldNode := v1.Node{
			ObjectMeta: metav1.ObjectMeta{
				Labels: map[string]string{"a": "1"},
			},
		}
		newNode := v1.Node{
			ObjectMeta: metav1.ObjectMeta{
				Labels: map[string]string{"a": "2"},
			},
		}

		res := filterRelevantNodeUpdates().Update(event.UpdateEvent{ObjectOld: &oldNode, ObjectNew: &newNode})
		Expect(res).To(BeTrue())
	})

	It("should return true if NodeInfo changed", func() {
		oldNode := v1.Node{
			Status: v1.NodeStatus{
				NodeInfo: v1.NodeSystemInfo{KernelVersion: "1"},
			},
		}
		newNode := v1.Node{
			Status: v1.NodeStatus{
				NodeInfo: v1.NodeSystemInfo{KernelVersion: "2"},
			},
		}

		res := filterRelevantNodeUpdates().Update(event.UpdateEvent{ObjectOld: &oldNode, ObjectNew: &newNode})
		Expect(res).To(BeTrue())
	})

	It("should return true if Ready condition transitioned from NotReady to Ready", func() {
		oldNode := v1.Node{
			Status: v1.NodeStatus{
				Conditions: []v1.NodeCondition{
					{
						Type:   v1.NodeReady,
						Status: v1.ConditionFalse,
					},
				},
			},
		}
		newNode := v1.Node{
			Status: v1.NodeStatus{
				Conditions: []v1.NodeCondition{
					{
						Type:   v1.NodeReady,
						Status: v1.ConditionTrue,
					},
				},
			},
		}

		res := filterRelevantNodeUpdates().Update(event.UpdateEvent{ObjectOld: &oldNode, ObjectNew: &newNode})
		Expect(res).To(BeTrue())
	})

	It("should return false if Ready condition stays True", func() {
		oldNode := v1.Node{
			Status: v1.NodeStatus{
				Conditions: []v1.NodeCondition{
					{
						Type:   v1.NodeReady,
						Status: v1.ConditionTrue,
					},
				},
			},
		}
		newNode := v1.Node{
			Status: v1.NodeStatus{
				Conditions: []v1.NodeCondition{
					{
						Type:               v1.NodeReady,
						Status:             v1.ConditionTrue,
						LastHeartbeatTime:  metav1.NewTime(time.Now()),
						LastTransitionTime: metav1.NewTime(time.Now()),
					},
				},
			},
		}

		res := filterRelevantNodeUpdates().Update(event.UpdateEvent{ObjectOld: &oldNode, ObjectNew: &newNode})
		Expect(res).To(BeFalse())
	})
})

var _ = Describe("moduleBuildSuccess", func() {
	DescribeTable("should work as expected", func(buildControlledByModule, buildSucceeded, expectedRes bool) {
		newBuild := buildv1.Build{
			ObjectMeta: metav1.ObjectMeta{Name: "someBuild", Namespace: "moduleNamespace"},
		}
		if buildSucceeded {
			newBuild.Status.Phase = buildv1.BuildPhaseComplete
		}

		res := moduleBuildSuccess.Update(event.UpdateEvent{ObjectNew: &newBuild})
		Expect(res).To(Equal(expectedRes))

	},
		Entry("build succeeded", true, true, true),
		Entry("build not succeeded", true, false, false),
	)
})

var _ = Describe("kmmClusterClaimChanged", func() {
	updateFunc := kmmClusterClaimChanged.Update

	managedCluster1 := clusterv1.ManagedCluster{
		Status: clusterv1.ManagedClusterStatus{
			ClusterClaims: []clusterv1.ManagedClusterClaim{
				{
					Name:  constants.KernelVersionsClusterClaimName,
					Value: "a-kernel-version",
				},
			},
		},
	}
	managedCluster2 := clusterv1.ManagedCluster{
		Status: clusterv1.ManagedClusterStatus{
			ClusterClaims: []clusterv1.ManagedClusterClaim{
				{
					Name:  constants.KernelVersionsClusterClaimName,
					Value: "another-kernel-version",
				},
			},
		},
	}

	DescribeTable(
		"should work as expected",
		func(updateEvent event.UpdateEvent, expectedResult bool) {
			Expect(
				updateFunc(updateEvent),
			).To(
				Equal(expectedResult),
			)
		},
		Entry(nil, event.UpdateEvent{ObjectOld: &v1.Pod{}, ObjectNew: &clusterv1.ManagedCluster{}}, false),
		Entry(nil, event.UpdateEvent{ObjectOld: &clusterv1.ManagedCluster{}, ObjectNew: &v1.Pod{}}, false),
		Entry(nil, event.UpdateEvent{ObjectOld: &managedCluster1, ObjectNew: &clusterv1.ManagedCluster{}}, false),
		Entry(nil, event.UpdateEvent{ObjectOld: &managedCluster1, ObjectNew: &managedCluster1}, false),
		Entry(nil, event.UpdateEvent{ObjectOld: &managedCluster1, ObjectNew: &managedCluster2}, true),
	)
})

var _ = Describe("ListModulesForNMC", func() {
	const (
		namespace0 = "namespace0"
		name0      = "name0"
		namespace1 = "namespace1"
		name1      = "name1"
		namespace2 = "namespace2"
		name2      = "name2"
	)

	It("should work as expected", func() {
		nmcObj := &kmmv1beta1.NodeModulesConfig{
			ObjectMeta: metav1.ObjectMeta{
				Labels: map[string]string{
					"abc": "def",
					nmc.ModuleConfiguredLabel(namespace0, name0): "",
					nmc.ModuleInUseLabel(namespace0, name0):      "",
					nmc.ModuleConfiguredLabel(namespace1, name1): "",
					nmc.ModuleInUseLabel(namespace2, name2):      "",
				},
			},
		}

		Expect(
			ListModulesForNMC(context.TODO(), nmcObj),
		).To(
			ConsistOf(
				reconcile.Request{NamespacedName: types.NamespacedName{Namespace: namespace0, Name: name0}},
				reconcile.Request{NamespacedName: types.NamespacedName{Namespace: namespace1, Name: name1}},
				reconcile.Request{NamespacedName: types.NamespacedName{Namespace: namespace2, Name: name2}},
			),
		)
	})
})

var _ = Describe("ModuleReconcilerNodePredicate", func() {
	var p predicate.Predicate

	BeforeEach(func() {
		p = ModuleReconcilerNodePredicate()
	})

	It("should return true for creations", func() {
		ev := event.CreateEvent{
			Object: &v1.Node{},
		}

		Expect(
			p.Create(ev),
		).To(
			BeTrue(),
		)
	})

	It("should return true for label updates", func() {
		ev := event.UpdateEvent{
			ObjectOld: &v1.Node{},
			ObjectNew: &v1.Node{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{"some label": "some value"},
				},
			},
		}

		Expect(
			p.Update(ev),
		).To(
			BeTrue(),
		)
	})
	It("should return false for deletions", func() {
		ev := event.DeleteEvent{
			Object: &v1.Node{},
		}

		Expect(
			p.Delete(ev),
		).To(
			BeFalse(),
		)
	})
})

var _ = Describe("InitramfsModuleLabelReconcilerNodePredicate", func() {
	var p predicate.Predicate

	BeforeEach(func() {
		p = InitramfsModuleLabelReconcilerNodePredicate()
	})

	worker := func(name string) *v1.Node {
		return &v1.Node{
			ObjectMeta: metav1.ObjectMeta{
				Name:   name,
				Labels: map[string]string{workerNodeLabelKey: ""},
			},
		}
	}

	It("accepts a node create", func() {
		node := &v1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}}

		Expect(p.Create(event.CreateEvent{Object: node})).To(BeTrue())
	})

	It("accepts an update that changes taints", func() {
		oldNode := worker("w1")
		newNode := oldNode.DeepCopy()
		newNode.Spec.Taints = []v1.Taint{{
			Key:    "node.kubernetes.io/not-ready",
			Effect: v1.TaintEffectNoSchedule,
		}}

		Expect(p.Update(event.UpdateEvent{ObjectOld: oldNode, ObjectNew: newNode})).To(BeTrue())
	})

	It("rejects an update that changes only the Ready condition", func() {
		oldNode := worker("w1")
		newNode := oldNode.DeepCopy()
		newNode.Status.Conditions = []v1.NodeCondition{{
			Type:   v1.NodeReady,
			Status: v1.ConditionTrue,
		}}

		Expect(p.Update(event.UpdateEvent{ObjectOld: oldNode, ObjectNew: newNode})).To(BeFalse())
	})

	It("accepts an update that changes any label", func() {
		ev := event.UpdateEvent{
			ObjectOld: &v1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}},
			ObjectNew: &v1.Node{ObjectMeta: metav1.ObjectMeta{
				Name:   "n1",
				Labels: map[string]string{"kmm-test": "initramfs"},
			}},
		}

		Expect(p.Update(ev)).To(BeTrue())
	})

	It("accepts an update that changes a label on an existing worker", func() {
		oldNode := worker("w1")
		newNode := oldNode.DeepCopy()
		newNode.Labels["kmm-test"] = "initramfs"

		Expect(p.Update(event.UpdateEvent{ObjectOld: oldNode, ObjectNew: newNode})).To(BeTrue())
	})

	It("rejects an update that does not change labels", func() {
		oldNode := worker("w1")
		newNode := oldNode.DeepCopy()
		newNode.Status.NodeInfo.KernelVersion = "6.1.0"

		Expect(p.Update(event.UpdateEvent{ObjectOld: oldNode, ObjectNew: newNode})).To(BeFalse())
	})

	It("accepts an update that changes the current MachineOS image", func() {
		oldNode := worker("w1")
		oldNode.Annotations = map[string]string{"machineconfiguration.openshift.io/currentImage": "os@sha256:old"}
		newNode := oldNode.DeepCopy()
		newNode.Annotations["machineconfiguration.openshift.io/currentImage"] = "os@sha256:new"

		Expect(p.Update(event.UpdateEvent{ObjectOld: oldNode, ObjectNew: newNode})).To(BeTrue())
	})

	It("rejects deletion and generic events", func() {
		Expect(p.Delete(event.DeleteEvent{Object: worker("w1")})).To(BeFalse())
		Expect(p.Generic(event.GenericEvent{Object: worker("w1")})).To(BeFalse())
	})
})

var _ = Describe("InitramfsModuleLabelReconcilerMachineOSConfigPredicate", func() {
	p := InitramfsModuleLabelReconcilerMachineOSConfigPredicate()

	It("accepts the shared MachineOSConfig create, relevant updates, and delete", func() {
		oldConfig := &mcfgv1.MachineOSConfig{ObjectMeta: metav1.ObjectMeta{Name: "kmm-initramfs"}}
		newConfig := oldConfig.DeepCopy()
		newConfig.Status.CurrentImagePullSpec = "os@sha256:new"

		Expect(p.Create(event.CreateEvent{Object: newConfig})).To(BeTrue())
		Expect(p.Update(event.UpdateEvent{ObjectOld: oldConfig, ObjectNew: newConfig})).To(BeTrue())
		Expect(p.Delete(event.DeleteEvent{Object: newConfig})).To(BeTrue())
	})

	It("ignores other MachineOSConfigs and metadata-only updates", func() {
		other := &mcfgv1.MachineOSConfig{ObjectMeta: metav1.ObjectMeta{Name: "other"}}
		oldConfig := &mcfgv1.MachineOSConfig{ObjectMeta: metav1.ObjectMeta{Name: "kmm-initramfs"}}
		newConfig := oldConfig.DeepCopy()
		newConfig.ResourceVersion = "2"

		Expect(p.Create(event.CreateEvent{Object: other})).To(BeFalse())
		Expect(p.Update(event.UpdateEvent{ObjectOld: oldConfig, ObjectNew: newConfig})).To(BeFalse())
		Expect(p.Delete(event.DeleteEvent{Object: other})).To(BeFalse())
	})

	It("ignores status updates that do not touch the current image pull spec", func() {
		oldConfig := &mcfgv1.MachineOSConfig{
			ObjectMeta: metav1.ObjectMeta{Name: "kmm-initramfs"},
			Status: mcfgv1.MachineOSConfigStatus{
				CurrentImagePullSpec: "os@sha256:current",
				Conditions:           []metav1.Condition{},
			},
		}
		newConfig := oldConfig.DeepCopy()
		newConfig.Status.Conditions = []metav1.Condition{
			{Type: "Available", Status: "True", LastTransitionTime: metav1.Now()},
		}

		Expect(p.Update(event.UpdateEvent{ObjectOld: oldConfig, ObjectNew: newConfig})).To(BeFalse())
	})

})

var _ = Describe("InitramfsModuleReconcilerDTKPredicate", func() {
	const (
		firstRef   = "quay.io/openshift-release-dev/ocp-v4.0-art-dev@sha256:111"
		nextRef    = "quay.io/openshift-release-dev/ocp-v4.0-art-dev@sha256:222"
		mutableRef = "quay.io/openshift-release-dev/ocp-v4.0-art-dev:latest"
	)
	dtkKey := types.NamespacedName{Namespace: "openshift", Name: "driver-toolkit"}
	p := InitramfsModuleReconcilerDTKPredicate("latest")

	dtkStream := func(ref string) *imagev1.ImageStream {
		stream := &imagev1.ImageStream{ObjectMeta: metav1.ObjectMeta{
			Name: dtkKey.Name, Namespace: dtkKey.Namespace,
		}}
		if ref != "" {
			stream.Status.Tags = []imagev1.NamedTagEventList{{
				Tag: "latest", Items: []imagev1.TagEvent{{DockerImageReference: ref}},
			}}
		}
		return stream
	}

	It("admits the Driver Toolkit ImageStream at creation", func() {
		Expect(p.Create(event.CreateEvent{Object: dtkStream("")})).To(BeTrue())
	})

	DescribeTable("watches the RHEL 10 import when configured",
		func(latestRef, rhel10Ref string, expected bool) {
			rhel10Predicate := InitramfsModuleReconcilerDTKPredicate("latest-rhel-10")
			oldStream := dtkStream(firstRef)
			oldStream.Status.Tags = append(oldStream.Status.Tags, imagev1.NamedTagEventList{
				Tag: "latest-rhel-10", Items: []imagev1.TagEvent{{DockerImageReference: firstRef}},
			})
			newStream := oldStream.DeepCopy()
			newStream.Status.Tags[0].Items[0].DockerImageReference = latestRef
			newStream.Status.Tags[1].Items[0].DockerImageReference = rhel10Ref

			Expect(rhel10Predicate.Update(event.UpdateEvent{ObjectOld: oldStream, ObjectNew: newStream})).To(Equal(expected))
		},
		Entry("admits a change to latest-rhel-10", firstRef, nextRef, true),
		Entry("ignores a change to latest alone", nextRef, firstRef, false),
	)

	DescribeTable("uses the current import reference when image IDs are missing",
		func(oldReference, newReference string, expected bool) {
			update := event.UpdateEvent{ObjectOld: dtkStream(oldReference), ObjectNew: dtkStream(newReference)}
			Expect(p.Update(update)).To(Equal(expected))
		},
		Entry("admits the first import of latest", "", firstRef, true),
		Entry("admits a different current image", firstRef, nextRef, true),
		Entry("rejects the removal of latest", firstRef, "", false),
		Entry("rejects an unchanged latest image", firstRef, firstRef, false),
	)

	DescribeTable("compares the imported image IDs when available",
		func(oldReference, newReference, newID string, expected bool) {
			oldStream := dtkStream(oldReference)
			oldStream.Status.Tags[0].Items[0].Image = "sha256:111"
			newStream := dtkStream(newReference)
			newStream.Status.Tags[0].Items[0].Image = newID

			Expect(p.Update(event.UpdateEvent{ObjectOld: oldStream, ObjectNew: newStream})).To(Equal(expected))
		},
		Entry("admits a new image with the same pull reference", mutableRef, mutableRef, "sha256:222", true),
		Entry("rejects a new pull reference for the same image", firstRef, "registry.example.com/openshift/driver-toolkit@sha256:111", "sha256:111", false),
	)

	DescribeTable("rejects updates that leave the current latest import in place",
		func(modify func(*imagev1.ImageStream)) {
			oldStream := dtkStream(firstRef)
			newStream := oldStream.DeepCopy()
			modify(newStream)

			Expect(p.Update(event.UpdateEvent{ObjectOld: oldStream, ObjectNew: newStream})).To(BeFalse())
		},
		Entry("spec change", func(stream *imagev1.ImageStream) {
			stream.Spec.Tags = []imagev1.TagReference{{Name: "latest", From: &v1.ObjectReference{Kind: "DockerImage", Name: nextRef}}}
		}),
		Entry("history change", func(stream *imagev1.ImageStream) {
			tag := &stream.Status.Tags[0]
			tag.Items = append(tag.Items, imagev1.TagEvent{DockerImageReference: nextRef})
		}),
		Entry("another tag", func(stream *imagev1.ImageStream) {
			stream.Status.Tags = append(stream.Status.Tags, imagev1.NamedTagEventList{
				Tag: "416.94.202401010001-0", Items: []imagev1.TagEvent{{DockerImageReference: nextRef}},
			})
		}),
		Entry("metadata change", func(stream *imagev1.ImageStream) {
			stream.Annotations = map[string]string{"check": "updated"}
		}),
	)

	DescribeTable("rejects create and update events for another ImageStream",
		func(key types.NamespacedName) {
			stream := dtkStream(firstRef)
			stream.Namespace, stream.Name = key.Namespace, key.Name
			updated := stream.DeepCopy()
			updated.Status.Tags[0].Items[0].DockerImageReference = nextRef

			Expect(p.Create(event.CreateEvent{Object: stream})).To(BeFalse())
			Expect(p.Update(event.UpdateEvent{ObjectOld: stream, ObjectNew: updated})).To(BeFalse())
		},
		Entry("different name", types.NamespacedName{Namespace: "openshift", Name: "other"}),
		Entry("different namespace", types.NamespacedName{Namespace: "other", Name: "driver-toolkit"}),
	)

	It("rejects delete and generic events for the Driver Toolkit", func() {
		Expect(p.Delete(event.DeleteEvent{Object: dtkStream(firstRef)})).To(BeFalse())
		Expect(p.Generic(event.GenericEvent{Object: dtkStream(firstRef)})).To(BeFalse())
	})
})

var _ = Describe("InitramfsModuleReconcilerMICPredicate", func() {
	var p predicate.Predicate

	BeforeEach(func() {
		p = InitramfsModuleReconcilerMICPredicate()
	})

	micWithStatus := func(status kmmv1beta1.ImageState) *kmmv1beta1.ModuleImagesConfig {
		return &kmmv1beta1.ModuleImagesConfig{
			ObjectMeta: metav1.ObjectMeta{Name: "irm-nic", Namespace: "ns"},
			Spec: kmmv1beta1.ModuleImagesConfigSpec{
				Images: []kmmv1beta1.ModuleImageSpec{{Image: "registry.example.com/kmods/nic:v1-6.1.0"}},
			},
			Status: kmmv1beta1.ModuleImagesConfigStatus{
				ImagesStates: []kmmv1beta1.ModuleImageState{{
					Image:  "registry.example.com/kmods/nic:v1-6.1.0",
					Status: status,
				}},
			},
		}
	}

	It("rejects create, delete, and generic events", func() {
		micObj := micWithStatus(kmmv1beta1.ImageExists)

		Expect(p.Create(event.CreateEvent{Object: micObj})).To(BeFalse())
		Expect(p.Delete(event.DeleteEvent{Object: micObj})).To(BeFalse())
		Expect(p.Generic(event.GenericEvent{Object: micObj})).To(BeFalse())
	})

	It("rejects an update that does not change status", func() {
		oldMIC := micWithStatus(kmmv1beta1.ImageDoesNotExist)
		newMIC := oldMIC.DeepCopy()
		newMIC.Spec.Images[0].KernelVersion = "6.1.0"

		Expect(p.Update(event.UpdateEvent{ObjectOld: oldMIC, ObjectNew: newMIC})).To(BeFalse())
	})

	It("accepts an update that changes image status", func() {
		oldMIC := micWithStatus(kmmv1beta1.ImageDoesNotExist)
		newMIC := micWithStatus(kmmv1beta1.ImageExists)

		Expect(p.Update(event.UpdateEvent{ObjectOld: oldMIC, ObjectNew: newMIC})).To(BeTrue())
	})

	It("rejects an update of a different type", func() {
		node := &v1.Node{ObjectMeta: metav1.ObjectMeta{Name: "w1"}}

		Expect(p.Update(event.UpdateEvent{ObjectOld: node, ObjectNew: node})).To(BeFalse())
	})
})

var _ = Describe("FindInitramfsModulesForNode", func() {
	var ctx context.Context

	BeforeEach(func() {
		mockCtrl = gomock.NewController(GinkgoT())
		clnt = mockClient.NewMockClient(mockCtrl)
		f = New(clnt, nil)
		ctx = context.Background()
	})

	It("returns no requests when listing InitramfsModules fails", func() {
		clnt.EXPECT().List(ctx, gomock.Any()).Return(errors.New("list failed"))

		node := &v1.Node{ObjectMeta: metav1.ObjectMeta{
			Name:   "w1",
			Labels: map[string]string{workerNodeLabelKey: ""},
		}}

		Expect(f.FindInitramfsModulesForNode(ctx, node)).To(BeEmpty())
	})

	It("returns no requests when the cluster has no InitramfsModule", func() {
		clnt.EXPECT().List(ctx, gomock.Any()).Return(nil)

		node := &v1.Node{ObjectMeta: metav1.ObjectMeta{
			Name:   "w1",
			Labels: map[string]string{workerNodeLabelKey: ""},
		}}

		Expect(f.FindInitramfsModulesForNode(ctx, node)).To(BeEmpty())
	})

	It("enqueues the single InitramfsModule for a node that is not a worker", func() {
		irm := kmmv1beta1.InitramfsModule{
			ObjectMeta: metav1.ObjectMeta{Name: "nic", Namespace: "ns"},
		}
		clnt.EXPECT().List(ctx, gomock.Any()).DoAndReturn(
			func(_ interface{}, list *kmmv1beta1.InitramfsModuleList, _ ...interface{}) error {
				list.Items = []kmmv1beta1.InitramfsModule{irm}
				return nil
			},
		)

		node := &v1.Node{ObjectMeta: metav1.ObjectMeta{
			Name:   "n1",
			Labels: map[string]string{"kmm-test": "initramfs"},
		}}

		Expect(f.FindInitramfsModulesForNode(ctx, node)).To(Equal([]reconcile.Request{{
			NamespacedName: types.NamespacedName{Name: "nic", Namespace: "ns"},
		}}))
	})

	It("enqueues the single InitramfsModule for a worker node", func() {
		irm := kmmv1beta1.InitramfsModule{
			ObjectMeta: metav1.ObjectMeta{Name: "nic", Namespace: "ns"},
		}
		clnt.EXPECT().List(ctx, gomock.Any()).DoAndReturn(
			func(_ interface{}, list *kmmv1beta1.InitramfsModuleList, _ ...interface{}) error {
				list.Items = []kmmv1beta1.InitramfsModule{irm}
				return nil
			},
		)

		node := &v1.Node{ObjectMeta: metav1.ObjectMeta{
			Name:   "w1",
			Labels: map[string]string{workerNodeLabelKey: ""},
		}}

		Expect(f.FindInitramfsModulesForNode(ctx, node)).To(Equal([]reconcile.Request{{
			NamespacedName: types.NamespacedName{Name: "nic", Namespace: "ns"},
		}}))
	})
})

var _ = Describe("FindInitramfsModulesForDTK", func() {
	var ctx context.Context

	BeforeEach(func() {
		mockCtrl = gomock.NewController(GinkgoT())
		clnt = mockClient.NewMockClient(mockCtrl)
		f = New(clnt, nil)
		ctx = context.Background()
	})

	stream := &imagev1.ImageStream{ObjectMeta: metav1.ObjectMeta{
		Name: "driver-toolkit", Namespace: "openshift",
	}}

	It("returns the InitramfsModule request in its own namespace", func() {
		irmKey := types.NamespacedName{Name: "nic", Namespace: "modules"}
		clnt.EXPECT().List(ctx, gomock.Any()).DoAndReturn(
			func(_ context.Context, list *kmmv1beta1.InitramfsModuleList, _ ...client.ListOption) error {
				list.Items = []kmmv1beta1.InitramfsModule{{
					ObjectMeta: metav1.ObjectMeta{Name: irmKey.Name, Namespace: irmKey.Namespace},
				}}
				return nil
			},
		)

		Expect(f.FindInitramfsModulesForDTK(ctx, stream)).To(Equal([]reconcile.Request{{NamespacedName: irmKey}}))
	})

	It("returns no request when the cluster has no InitramfsModule", func() {
		clnt.EXPECT().List(ctx, gomock.Any()).Return(nil)

		Expect(f.FindInitramfsModulesForDTK(ctx, stream)).To(BeEmpty())
	})

	It("returns no request when listing InitramfsModules fails", func() {
		clnt.EXPECT().List(ctx, gomock.Any()).Return(errors.New("list failed"))

		Expect(f.FindInitramfsModulesForDTK(ctx, stream)).To(BeEmpty())
	})
})

var _ = Describe("KernelDTKReconcilerPredicate", func() {
	const kernelVersion = "1.2.3"

	var p predicate.Predicate

	BeforeEach(func() {
		mockCtrl = gomock.NewController(GinkgoT())
		f = New(nil, nil)
		p = KernelDTKReconcilerPredicate()
	})

	It("should return true on CREATE events", func() {
		ev := event.CreateEvent{
			Object: &v1.Node{},
		}

		Expect(
			p.Create(ev),
		).To(
			BeTrue(),
		)
	})

	It("should return false on UPDATE events if the data hasn't changed", func() {

		By("kernel version hasn't changed")

		ev := event.UpdateEvent{
			ObjectNew: &v1.Node{
				Status: v1.NodeStatus{
					NodeInfo: v1.NodeSystemInfo{KernelVersion: kernelVersion},
				},
			},
			ObjectOld: &v1.Node{
				Status: v1.NodeStatus{
					NodeInfo: v1.NodeSystemInfo{KernelVersion: kernelVersion},
				},
			},
		}

		Expect(
			p.Update(ev),
		).To(
			BeFalse(),
		)

		By("os image version in nodeInfo hasn't changed")

		const osImageVersion = "411.86"

		ev = event.UpdateEvent{
			ObjectNew: &v1.Node{
				Status: v1.NodeStatus{
					NodeInfo: v1.NodeSystemInfo{OSImage: osImageVersion},
				},
			},
			ObjectOld: &v1.Node{
				Status: v1.NodeStatus{
					NodeInfo: v1.NodeSystemInfo{OSImage: osImageVersion},
				},
			},
		}

		Expect(
			p.Update(ev),
		).To(
			BeFalse(),
		)
	})

	It("should return true on UPDATE events if the data has changed", func() {

		By("kernel version in nodeInfo has changed")

		ev := event.UpdateEvent{
			ObjectNew: &v1.Node{
				Status: v1.NodeStatus{
					NodeInfo: v1.NodeSystemInfo{KernelVersion: kernelVersion},
				},
			},
			ObjectOld: &v1.Node{
				Status: v1.NodeStatus{
					NodeInfo: v1.NodeSystemInfo{KernelVersion: "old-kernel-version"},
				},
			},
		}

		Expect(
			p.Update(ev),
		).To(
			BeTrue(),
		)

		By("os image version in nodeInfo has changed")

		ev = event.UpdateEvent{
			ObjectNew: &v1.Node{
				Status: v1.NodeStatus{
					NodeInfo: v1.NodeSystemInfo{OSImage: "412.86"},
				},
			},
			ObjectOld: &v1.Node{
				Status: v1.NodeStatus{
					NodeInfo: v1.NodeSystemInfo{OSImage: "411.86"},
				},
			},
		}

		Expect(
			p.Update(ev),
		).To(
			BeTrue(),
		)
	})

	It("should return false on DELETE events", func() {
		ev := event.DeleteEvent{
			Object: &v1.Node{},
		}

		Expect(
			p.Delete(ev),
		).To(
			BeFalse(),
		)
	})
})

var _ = Describe("NodeUpdateKernelChangedPredicate", func() {
	updateFunc := NodeUpdateKernelChangedPredicate().Update

	node1 := v1.Node{
		Status: v1.NodeStatus{
			NodeInfo: v1.NodeSystemInfo{KernelVersion: "v1"},
		},
	}

	node2 := v1.Node{
		Status: v1.NodeStatus{
			NodeInfo: v1.NodeSystemInfo{KernelVersion: "v2"},
		},
	}

	DescribeTable(
		"should work as expected",
		func(updateEvent event.UpdateEvent, expectedResult bool) {
			Expect(
				updateFunc(updateEvent),
			).To(
				Equal(expectedResult),
			)
		},
		Entry(nil, event.UpdateEvent{ObjectOld: &v1.Pod{}, ObjectNew: &v1.Node{}}, false),
		Entry(nil, event.UpdateEvent{ObjectOld: &v1.Node{}, ObjectNew: &v1.Pod{}}, false),
		Entry(nil, event.UpdateEvent{ObjectOld: &v1.Node{}, ObjectNew: &v1.Pod{}}, false),
		Entry(nil, event.UpdateEvent{ObjectOld: &node1, ObjectNew: &node1}, false),
		Entry(nil, event.UpdateEvent{ObjectOld: &node1, ObjectNew: &node2}, true),
	)
})

var _ = Describe("FindModulesForNode", func() {
	BeforeEach(func() {
		mockCtrl = gomock.NewController(GinkgoT())
		clnt = mockClient.NewMockClient(mockCtrl)
		f = New(clnt, nil)
	})

	ctx := context.Background()

	It("should return nothing if there are no modules", func() {
		clnt.EXPECT().List(context.Background(), gomock.Any(), gomock.Any())

		Expect(
			f.FindModulesForNode(ctx, &v1.Node{}),
		).To(
			BeEmpty(),
		)
	})

	It("should return nothing if the node labels match no module", func() {
		mod := kmmv1beta1.Module{
			Spec: kmmv1beta1.ModuleSpec{
				Selector: map[string]string{"key": "value"},
			},
		}

		clnt.EXPECT().List(context.Background(), gomock.Any(), gomock.Any()).DoAndReturn(
			func(_ interface{}, list *kmmv1beta1.ModuleList, _ ...interface{}) error {
				list.Items = []kmmv1beta1.Module{mod}
				return nil
			},
		)

		Expect(
			f.FindModulesForNode(ctx, &v1.Node{}),
		).To(
			BeEmpty(),
		)
	})

	It("should return only modules matching the node", func() {
		nodeLabels := map[string]string{"key": "value"}

		node := v1.Node{
			ObjectMeta: metav1.ObjectMeta{Labels: nodeLabels},
		}

		const mod1Name = "mod1"

		mod1 := kmmv1beta1.Module{
			ObjectMeta: metav1.ObjectMeta{Name: mod1Name},
			Spec:       kmmv1beta1.ModuleSpec{Selector: nodeLabels},
		}

		mod2 := kmmv1beta1.Module{
			ObjectMeta: metav1.ObjectMeta{Name: "mod2"},
			Spec: kmmv1beta1.ModuleSpec{
				Selector: map[string]string{"other-key": "other-value"},
			},
		}
		clnt.EXPECT().List(context.Background(), gomock.Any(), gomock.Any()).DoAndReturn(
			func(_ interface{}, list *kmmv1beta1.ModuleList, _ ...interface{}) error {
				list.Items = []kmmv1beta1.Module{mod1, mod2}
				return nil
			},
		)

		expectedReq := reconcile.Request{
			NamespacedName: types.NamespacedName{Name: mod1Name},
		}

		reqs := f.FindModulesForNode(ctx, &node)
		Expect(reqs).To(Equal([]reconcile.Request{expectedReq}))
	})
})

var _ = Describe("FindModulesForNMCNodeChange", func() {
	BeforeEach(func() {
		mockCtrl = gomock.NewController(GinkgoT())
		clnt = mockClient.NewMockClient(mockCtrl)
		nmcHelper = nmc.NewMockHelper(mockCtrl)
		f = New(clnt, nmcHelper)
	})

	ctx := context.Background()

	It("should return nothing if there are no modules and no NMC", func() {
		node := &v1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "some node"},
		}
		gomock.InOrder(
			clnt.EXPECT().List(ctx, gomock.Any(), gomock.Any()).Return(nil),
			nmcHelper.EXPECT().Get(ctx, node.Name).Return(nil, apierrors.NewNotFound(schema.GroupResource{}, node.Name)),
		)

		res := f.FindModulesForNMCNodeChange(ctx, node)
		Expect(res).To(BeEmpty())
	})

	It("should return nothing if the node labels match no module and NMC spec is empty", func() {
		mod := kmmv1beta1.Module{
			Spec: kmmv1beta1.ModuleSpec{
				Selector: map[string]string{"key": "value"},
			},
		}
		node := &v1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "some node"},
		}

		nmc := kmmv1beta1.NodeModulesConfig{}

		gomock.InOrder(
			clnt.EXPECT().List(context.Background(), gomock.Any(), gomock.Any()).DoAndReturn(
				func(_ interface{}, list *kmmv1beta1.ModuleList, _ ...interface{}) error {
					list.Items = []kmmv1beta1.Module{mod}
					return nil
				},
			),
			nmcHelper.EXPECT().Get(ctx, node.Name).Return(&nmc, nil),
		)
		res := f.FindModulesForNMCNodeChange(ctx, node)
		Expect(res).To(BeEmpty())
	})

	It("should return modules matching node's label and modules in the NMC spec", func() {
		mod := kmmv1beta1.Module{
			ObjectMeta: metav1.ObjectMeta{Name: "module name", Namespace: "module namespace"},
			Spec: kmmv1beta1.ModuleSpec{
				Selector: map[string]string{"key": "value"},
			},
		}
		nodeLabels := map[string]string{"key": "value"}
		node := &v1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "some node", Labels: nodeLabels},
		}

		nmc := kmmv1beta1.NodeModulesConfig{
			Spec: kmmv1beta1.NodeModulesConfigSpec{
				Modules: []kmmv1beta1.NodeModuleSpec{
					{
						ModuleItem: kmmv1beta1.ModuleItem{
							Name:      "new module name",
							Namespace: "new module namespace",
						},
					},
					{
						ModuleItem: kmmv1beta1.ModuleItem{
							Name:      "module name",
							Namespace: "module namespace",
						},
					},
				},
			},
		}

		gomock.InOrder(
			clnt.EXPECT().List(context.Background(), gomock.Any(), gomock.Any()).DoAndReturn(
				func(_ interface{}, list *kmmv1beta1.ModuleList, _ ...interface{}) error {
					list.Items = []kmmv1beta1.Module{mod}
					return nil
				},
			),
			nmcHelper.EXPECT().Get(ctx, node.Name).Return(&nmc, nil),
		)
		res := f.FindModulesForNMCNodeChange(ctx, node)

		expectedReq := []reconcile.Request{
			{
				NamespacedName: types.NamespacedName{Name: mod.Name, Namespace: mod.Namespace},
			},
			{
				NamespacedName: types.NamespacedName{Name: "new module name", Namespace: "new module namespace"},
			},
		}
		Expect(res).Should(ConsistOf(expectedReq))
	})
})

var _ = Describe("FindManagedClusterModulesForCluster", func() {
	BeforeEach(func() {
		mockCtrl = gomock.NewController(GinkgoT())
		clnt = mockClient.NewMockClient(mockCtrl)
		f = New(clnt, nil)
	})

	ctx := context.Background()

	It("should return nothing if there are no ManagedClusterModules", func() {
		clnt.EXPECT().List(context.Background(), gomock.Any(), gomock.Any())

		Expect(
			f.FindManagedClusterModulesForCluster(ctx, &clusterv1.ManagedCluster{}),
		).To(
			BeEmpty(),
		)
	})

	It("should return nothing if the cluster labels match no ManagedClusterModule", func() {
		mod := hubv1beta1.ManagedClusterModule{
			Spec: hubv1beta1.ManagedClusterModuleSpec{
				Selector: map[string]string{"key": "value"},
			},
		}

		clnt.EXPECT().List(context.Background(), gomock.Any(), gomock.Any()).DoAndReturn(
			func(_ interface{}, list *hubv1beta1.ManagedClusterModuleList, _ ...interface{}) error {
				list.Items = []hubv1beta1.ManagedClusterModule{mod}
				return nil
			},
		)

		Expect(
			f.FindManagedClusterModulesForCluster(ctx, &clusterv1.ManagedCluster{}),
		).To(
			BeEmpty(),
		)
	})

	It("should return only ManagedClusterModules matching the cluster", func() {
		clusterLabels := map[string]string{"key": "value"}

		cluster := clusterv1.ManagedCluster{
			ObjectMeta: metav1.ObjectMeta{
				Labels: clusterLabels,
			},
		}

		matchingMod := hubv1beta1.ManagedClusterModule{
			ObjectMeta: metav1.ObjectMeta{Name: "matching-mod"},
			Spec: hubv1beta1.ManagedClusterModuleSpec{
				Selector: clusterLabels,
			},
		}

		mod := hubv1beta1.ManagedClusterModule{
			ObjectMeta: metav1.ObjectMeta{Name: "mod"},
			Spec: hubv1beta1.ManagedClusterModuleSpec{
				Selector: map[string]string{"other-key": "other-value"},
			},
		}

		clnt.EXPECT().List(context.Background(), gomock.Any(), gomock.Any()).DoAndReturn(
			func(_ interface{}, list *hubv1beta1.ManagedClusterModuleList, _ ...interface{}) error {
				list.Items = []hubv1beta1.ManagedClusterModule{matchingMod, mod}
				return nil
			},
		)

		expectedReq := reconcile.Request{
			NamespacedName: types.NamespacedName{Name: matchingMod.Name},
		}

		reqs := f.FindManagedClusterModulesForCluster(ctx, &cluster)
		Expect(reqs).To(Equal([]reconcile.Request{expectedReq}))
	})
})

var _ = Describe("ManagedClusterModuleReconcilerManagedClusterPredicate", func() {
	var p predicate.Predicate

	BeforeEach(func() {
		f = New(nil, nil)
		p = f.ManagedClusterModuleReconcilerManagedClusterPredicate()
	})

	It("should return true for creations", func() {
		ev := event.CreateEvent{
			Object: &clusterv1.ManagedCluster{},
		}

		Expect(
			p.Create(ev),
		).To(
			BeTrue(),
		)
	})

	It("should return true for deletions", func() {
		ev := event.DeleteEvent{
			Object: &clusterv1.ManagedCluster{},
		}

		Expect(
			p.Delete(ev),
		).To(
			BeTrue(),
		)
	})

	It("should return true for label updates", func() {
		ev := event.UpdateEvent{
			ObjectOld: &clusterv1.ManagedCluster{},
			ObjectNew: &clusterv1.ManagedCluster{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{"key": "value"},
				},
			},
		}

		Expect(
			p.Update(ev),
		).To(
			BeTrue(),
		)
	})

	It("should return true for KMM ClusterClaim updates", func() {
		ev := event.UpdateEvent{
			ObjectOld: &clusterv1.ManagedCluster{},
			ObjectNew: &clusterv1.ManagedCluster{
				Status: clusterv1.ManagedClusterStatus{
					ClusterClaims: []clusterv1.ManagedClusterClaim{
						{
							Name:  constants.KernelVersionsClusterClaimName,
							Value: "a-kernel-version",
						},
					},
				},
			},
		}

		Expect(
			p.Update(ev),
		).To(
			BeTrue(),
		)
	})
})

var _ = Describe("DeletingPredicate", func() {
	now := metav1.Now()

	DescribeTable("should return the expected value",
		func(o client.Object, expected bool) {
			Expect(
				DeletingPredicate().Generic(event.GenericEvent{Object: o}),
			).To(
				Equal(expected),
			)
		},
		Entry(nil, &v1.Pod{ObjectMeta: metav1.ObjectMeta{DeletionTimestamp: &now}}, true),
		Entry(nil, &v1.Pod{}, false),
	)
})

var _ = Describe("MatchesNamespacedNamePredicate", func() {
	const (
		name      = "name"
		namespace = "namespace"
	)

	p := MatchesNamespacedNamePredicate(types.NamespacedName{Name: name, Namespace: namespace})

	DescribeTable("should return the expected value",
		func(nsn types.NamespacedName, expected bool) {
			cm := v1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: nsn.Name, Namespace: nsn.Namespace},
			}

			Expect(
				p.Create(event.CreateEvent{Object: &cm}),
			).To(
				Equal(expected),
			)
		},
		Entry("bad name", types.NamespacedName{Name: "other-name", Namespace: namespace}, false),
		Entry("bad namespace", types.NamespacedName{Name: name, Namespace: "other-namespace"}, false),
		Entry("both bad", types.NamespacedName{Name: "other-name", Namespace: "other-namespace"}, false),
		Entry("both good", types.NamespacedName{Name: name, Namespace: namespace}, true),
	)
})

var _ = Describe("PodReadinessChangedPredicate", func() {
	p := PodReadinessChangedPredicate(logr.Discard())

	DescribeTable(
		"should return the expected value",
		func(e event.UpdateEvent, expected bool) {
			Expect(p.Update(e)).To(Equal(expected))
		},
		Entry("objects are nil", event.UpdateEvent{}, true),
		Entry("old object is not a Pod", event.UpdateEvent{ObjectOld: &v1.Node{}}, true),
		Entry(
			"new object is not a Pod",
			event.UpdateEvent{
				ObjectOld: &v1.Pod{},
				ObjectNew: &v1.Node{},
			},
			true,
		),
		Entry(
			"both objects are pods with the same conditions",
			event.UpdateEvent{
				ObjectOld: &v1.Pod{},
				ObjectNew: &v1.Pod{},
			},
			false,
		),
		Entry(
			"both objects are pods with different conditions",
			event.UpdateEvent{
				ObjectOld: &v1.Pod{},
				ObjectNew: &v1.Pod{
					Status: v1.PodStatus{
						Conditions: []v1.PodCondition{
							{
								Type:   v1.PodReady,
								Status: v1.ConditionTrue,
							},
						},
					},
				},
			},
			true,
		),
	)
})

var _ = Describe("FindPreflightsForModule", func() {

	BeforeEach(func() {
		mockCtrl = gomock.NewController(GinkgoT())
		clnt = mockClient.NewMockClient(mockCtrl)
		f = New(clnt, nil)
	})

	ctx := context.Background()

	It("no preflight exists", func() {
		clnt.EXPECT().List(context.Background(), gomock.Any(), gomock.Any())

		res := f.EnqueueAllPreflightValidations(ctx, &kmmv1beta1.Module{})
		Expect(res).To(BeEmpty())
	})

	It("preflight exists", func() {
		preflight := kmmv1beta1.PreflightValidation{
			ObjectMeta: metav1.ObjectMeta{Name: "preflight"},
		}

		clnt.EXPECT().List(context.Background(), gomock.Any(), gomock.Any()).DoAndReturn(
			func(_ interface{}, list *kmmv1beta1.PreflightValidationList, _ ...interface{}) error {
				list.Items = []kmmv1beta1.PreflightValidation{preflight}
				return nil
			},
		)

		expectedRes := []reconcile.Request{
			reconcile.Request{
				NamespacedName: types.NamespacedName{Name: preflight.Name},
			},
		}

		res := f.EnqueueAllPreflightValidations(ctx, &kmmv1beta1.Module{})
		Expect(res).To(Equal(expectedRes))
	})

})

var _ = Describe("ImageStreamReconcilerPredicate", func() {

	var p predicate.Predicate = New(nil, nil).ImageStreamReconcilerPredicate()

	It("should return true on CREATE events", func() {
		ev := event.CreateEvent{
			Object: &imagev1.ImageStream{},
		}

		Expect(
			p.Create(ev),
		).To(
			BeTrue(),
		)
	})

	It("should return true on UPDATE events if any of the tags has changed", func() {

		ev := event.UpdateEvent{
			ObjectNew: &imagev1.ImageStream{
				Spec: imagev1.ImageStreamSpec{
					Tags: []imagev1.TagReference{
						{
							Name: "411.86.202210072320-0",
							From: &v1.ObjectReference{
								Name: "quay.io/openshift-release-dev/ocp-v4.0-art-dev@sha256:111",
							},
						},
					},
				},
			},
			ObjectOld: &imagev1.ImageStream{
				Spec: imagev1.ImageStreamSpec{
					Tags: []imagev1.TagReference{
						{
							Name: "412.86.202210072320-0",
							From: &v1.ObjectReference{
								Name: "quay.io/openshift-release-dev/ocp-v4.0-art-dev@sha256:222",
							},
						},
					},
				},
			},
		}

		Expect(
			p.Update(ev),
		).To(
			BeTrue(),
		)
	})

	It("should return false on UPDATE events if non of the tags has changed", func() {

		is := imagev1.ImageStream{
			Status: imagev1.ImageStreamStatus{
				Tags: []imagev1.NamedTagEventList{
					{
						Tag: "411.86.202210072320-0",
						Items: []imagev1.TagEvent{
							{
								DockerImageReference: "quay.io/openshift-release-dev/ocp-v4.0-art-dev@sha256:111",
							},
						},
					},
				},
			},
		}

		ev := event.UpdateEvent{
			ObjectNew: &is,
			ObjectOld: &is,
		}

		Expect(
			p.Update(ev),
		).To(
			BeFalse(),
		)
	})

	It("should return true on DELETE events", func() {
		ev := event.DeleteEvent{
			Object: &imagev1.ImageStream{},
		}

		Expect(
			p.Delete(ev),
		).To(
			BeTrue(),
		)
	})
})

var _ = Describe("nodeTaintsChanged", func() {
	var (
		oldNode v1.Node
		newNode *v1.Node
	)

	BeforeEach(func() {
		oldNode = v1.Node{
			Status: v1.NodeStatus{
				Conditions: []v1.NodeCondition{
					{
						Type:   v1.NodeMemoryPressure,
						Status: v1.ConditionFalse,
					},
				},
			},
		}
		newNode = oldNode.DeepCopy()
	})

	taint1 := v1.Taint{
		Key:    "key1",
		Value:  "value1",
		Effect: v1.TaintEffectNoSchedule,
	}
	taint2 := v1.Taint{
		Key:    "key2",
		Value:  "value2",
		Effect: v1.TaintEffectPreferNoSchedule,
	}

	DescribeTable("Should return the expected value", func(oldTaint *v1.Taint, newTaint *v1.Taint, expected bool) {
		if newTaint != nil {
			newNode.Spec.Taints = append(newNode.Spec.Taints, *newTaint)
		}
		if oldTaint != nil {
			oldNode.Spec.Taints = append(oldNode.Spec.Taints, *oldTaint)
		}

		res := nodeTaintsChanged.Update(event.UpdateEvent{ObjectOld: &oldNode, ObjectNew: newNode})
		if expected {
			Expect(res).To(BeTrue())
		} else {
			Expect(res).To(BeFalse())
		}
	},
		Entry("no old taints, no new taints", nil, nil, false),
		Entry("taints are different between old and new", &taint1, &taint2, true),
		Entry("taints are equal between old and new", &taint2, &taint2, false),
	)
})
