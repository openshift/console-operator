package starter

import (
	// kube
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"

	// openshift
	"github.com/openshift/console-operator/pkg/api"
)

// routingConfigMapsGetter routes ConfigMap reads and writes by namespace:
// config-API namespaces go to the config client, everything else (the
// operand namespace) to the deployment client.
//
// It exists for the oidcsetup controller, whose CA copy reads a source
// ConfigMap in a config namespace and applies the target in the operand
// namespace. The vendored resourceapply.SyncPartialConfigMap does a live Get
// on the source namespace and deletes the target when the source is
// NotFound, so a single-side client would either read the wrong cluster or
// delete the operand's CA ConfigMap. In single mode this getter is not used
// and oidcsetup keeps the shared client.
type routingConfigMapsGetter struct {
	config corev1client.CoreV1Interface
	deploy corev1client.CoreV1Interface
}

var _ corev1client.ConfigMapsGetter = routingConfigMapsGetter{}

func (r routingConfigMapsGetter) ConfigMaps(namespace string) corev1client.ConfigMapInterface {
	if namespace == api.OpenShiftConfigNamespace || namespace == api.OpenShiftConfigManagedNamespace {
		return r.config.ConfigMaps(namespace)
	}
	return r.deploy.ConfigMaps(namespace)
}
