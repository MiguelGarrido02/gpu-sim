package cluster

import (
	"context"
	"errors"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"
)

const testNamespace = "gpu-operator"

const testTopology = "../../topologies/two-racks-h100.yaml"

var (
	kaiResources = &metav1.APIResourceList{
		GroupVersion: "kai.scheduler/v1alpha1",
		APIResources: []metav1.APIResource{{Name: "topologies"}},
	}
	volcanoResources = &metav1.APIResourceList{
		GroupVersion: "topology.volcano.sh/v1alpha1",
		APIResources: []metav1.APIResource{{Name: "hypernodes"}},
	}
)

// newTestClient builds a client against a cluster that has fake-gpu-operator's H100 profile
// and serves only the given custom resources.
func newTestClient(served ...*metav1.APIResourceList) (*Client, *fake.Clientset) {
	kube := fake.NewClientset(&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "gpu-profile-h100", Namespace: testNamespace},
		Data: map[string]string{"profile.yaml": `
device_defaults: { name: "NVIDIA H100 80GB HBM3", architecture: "hopper" }
devices: [{ index: 0, pci: { bus_id: "0000:18:00.0" } }]
`},
	})
	kube.Resources = served

	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{
			kaiTopologyGVR: "TopologyList",
			hyperNodeGVR:   "HyperNodeList",
		})
	return &Client{kube: kube, dynamic: dyn, namespace: testNamespace}, kube
}

// TestApplyTopologySkipsMissingSchedulers covers the order the README prescribes: the
// cluster is built first and schedulers are installed on it afterwards.
func TestApplyTopologySkipsMissingSchedulers(t *testing.T) {
	for _, tc := range []struct {
		name           string
		served         []*metav1.APIResourceList
		wantApplied    []string
		wantSkipped    []string
		wantKAI        int
		wantHyperNodes bool
	}{
		{name: "no scheduler", wantSkipped: []string{"kai", "volcano"}},
		{
			name:        "only KAI",
			served:      []*metav1.APIResourceList{kaiResources},
			wantApplied: []string{"kai"}, wantSkipped: []string{"volcano"},
			wantKAI: 1,
		},
		{
			name:        "only Volcano",
			served:      []*metav1.APIResourceList{volcanoResources},
			wantApplied: []string{"volcano"}, wantSkipped: []string{"kai"},
			wantHyperNodes: true,
		},
		{
			name:        "both",
			served:      []*metav1.APIResourceList{kaiResources, volcanoResources},
			wantApplied: []string{"kai", "volcano"},
			wantKAI:     1, wantHyperNodes: true,
		},
		{
			name: "the API group without the resource",
			served: []*metav1.APIResourceList{{
				GroupVersion: "kai.scheduler/v1alpha1",
				APIResources: []metav1.APIResource{{Name: "somethingelse"}},
			}},
			wantSkipped: []string{"kai", "volcano"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			client, kube := newTestClient(tc.served...)

			res, err := client.ApplyTopology(ctx, testTopology)
			if err != nil {
				t.Fatalf("ApplyTopology: %v", err)
			}
			if !slices.Equal(res.Schedulers, tc.wantApplied) {
				t.Errorf("applied for %v, want %v", res.Schedulers, tc.wantApplied)
			}
			if !slices.Equal(res.Skipped, tc.wantSkipped) {
				t.Errorf("skipped %v, want %v", res.Skipped, tc.wantSkipped)
			}

			nodes, err := kube.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if len(nodes.Items) != 4 {
				t.Errorf("got %d nodes, want 4 whether or not a scheduler is installed", len(nodes.Items))
			}
			resourceSlices, err := kube.ResourceV1().ResourceSlices().List(ctx, metav1.ListOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if len(resourceSlices.Items) != 4 {
				t.Errorf("got %d ResourceSlices, want 4", len(resourceSlices.Items))
			}

			topologies, err := client.dynamic.Resource(kaiTopologyGVR).List(ctx, metav1.ListOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if len(topologies.Items) != tc.wantKAI {
				t.Errorf("got %d KAI topologies, want %d", len(topologies.Items), tc.wantKAI)
			}
			hyperNodes, err := client.dynamic.Resource(hyperNodeGVR).List(ctx, metav1.ListOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if got := len(hyperNodes.Items) > 0; got != tc.wantHyperNodes {
				t.Errorf("got %d HyperNodes, want some: %t", len(hyperNodes.Items), tc.wantHyperNodes)
			}
		})
	}
}

// TestApplyTopologyAgainAfterInstallingScheduler is the second half of that order: once the
// scheduler arrives, applying the same file again fills in what was skipped.
func TestApplyTopologyAgainAfterInstallingScheduler(t *testing.T) {
	ctx := context.Background()
	client, kube := newTestClient()

	if _, err := client.ApplyTopology(ctx, testTopology); err != nil {
		t.Fatalf("first apply: %v", err)
	}
	kube.Resources = []*metav1.APIResourceList{kaiResources}
	res, err := client.ApplyTopology(ctx, testTopology)
	if err != nil {
		t.Fatalf("second apply: %v", err)
	}
	if !res.HasScheduler("kai") || res.HasScheduler("volcano") {
		t.Errorf("applied for %v, want only kai", res.Schedulers)
	}
}

// TestApplyTopologyReportsDiscoveryErrors guards against reading "could not ask" as "not
// installed", which would quietly drop the topology on a cluster that needs it.
func TestApplyTopologyReportsDiscoveryErrors(t *testing.T) {
	client, kube := newTestClient(kaiResources)
	boom := errors.New("the API server is unavailable")
	kube.PrependReactor("get", "resource", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, boom
	})

	if _, err := client.ApplyTopology(context.Background(), testTopology); !errors.Is(err, boom) {
		t.Errorf("got error %v, want it to wrap %v", err, boom)
	}
}
