package cluster

import (
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// schedulerTopologies maps each scheduler that reads topology from its own objects to the
// resource those objects live in. Names match the ones a scenario uses for `scheduler:`.
//
// The stock kube-scheduler is absent because it reads nothing beyond the nodes themselves.
var schedulerTopologies = []struct {
	scheduler string
	resource  schema.GroupVersionResource
}{
	{"kai", kaiTopologyGVR},
	{"volcano", hyperNodeGVR},
}

// serves reports whether the cluster has the resource, that is, whether its CRD is installed.
//
// Asked of discovery rather than inferred from a failed read: for a custom resource the API
// server answers 404 both when the object is missing and when the whole CRD is, and the two
// call for opposite reactions.
func (c *Client) serves(gvr schema.GroupVersionResource) (bool, error) {
	list, err := c.kube.Discovery().ServerResourcesForGroupVersion(gvr.GroupVersion().String())
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("checking whether the cluster serves %s: %w", gvr.GroupResource(), err)
	}
	for _, resource := range list.APIResources {
		if resource.Name == gvr.Resource {
			return true, nil
		}
	}
	return false, nil
}
