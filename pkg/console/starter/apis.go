package starter

import (
	// standard lib
	"fmt"

	// kube
	"k8s.io/client-go/rest"

	// openshift
	"github.com/openshift/library-go/pkg/config/client"
	"github.com/openshift/library-go/pkg/controller/controllercmd"
)

// DualAPIOptions carries the kubeconfig paths for the two APIs the operator
// can be split across. Empty values keep the in-cluster configuration from
// the controller context, which makes both APIs the local cluster and leaves
// the default single-cluster behavior unchanged.
type DualAPIOptions struct {
	// ConfigKubeconfig is a kubeconfig file for the API serving custom
	// resources and cluster configuration. Empty means in-cluster.
	ConfigKubeconfig string
	// DeploymentKubeconfig is a kubeconfig file for the API receiving the
	// operand workloads. Empty means in-cluster.
	DeploymentKubeconfig string
}

// apiPair holds the JSON and protobuf REST configs for one API side (config
// or deployment). When the corresponding kubeconfig flag is unset, both
// fields are the controllerContext configs, passed through as the same
// pointers so the default path constructs clients exactly as before.
type apiPair struct {
	json  *rest.Config
	proto *rest.Config
}

// resolveAPIs resolves both kubeconfig flags. When both flags name the same
// path the file is loaded once and the result is shared, so pointing both
// flags at one kubeconfig stays in single mode (the pointer comparison in
// buildClients sees one shared pair instead of two separate loads of the
// same file).
func resolveAPIs(controllerContext *controllercmd.ControllerContext, options DualAPIOptions) (apiPair, apiPair, error) {
	configAPI, err := resolveAPI(controllerContext, options.ConfigKubeconfig)
	if err != nil {
		return apiPair{}, apiPair{}, err
	}
	if options.DeploymentKubeconfig == options.ConfigKubeconfig {
		return configAPI, configAPI, nil
	}
	deployAPI, err := resolveAPI(controllerContext, options.DeploymentKubeconfig)
	if err != nil {
		return apiPair{}, apiPair{}, err
	}
	return configAPI, deployAPI, nil
}

// resolveAPI returns the REST configs for one API side. An empty
// kubeconfigPath keeps the controllerContext configs (default identity).
// Otherwise the kubeconfig file is loaded and a protobuf variant is derived
// the same way controllercmd derives its ProtoKubeConfig
// (library-go controllercmd/builder.go).
func resolveAPI(controllerContext *controllercmd.ControllerContext, kubeconfigPath string) (apiPair, error) {
	if kubeconfigPath == "" {
		return apiPair{json: controllerContext.KubeConfig, proto: controllerContext.ProtoKubeConfig}, nil
	}

	cfg, err := client.GetKubeConfigOrInClusterConfig(kubeconfigPath, nil)
	if err != nil {
		return apiPair{}, fmt.Errorf("loading kubeconfig %q: %w", kubeconfigPath, err)
	}

	protoCfg := rest.CopyConfig(cfg)
	protoCfg.AcceptContentTypes = "application/vnd.kubernetes.protobuf,application/json"
	protoCfg.ContentType = "application/vnd.kubernetes.protobuf"
	return apiPair{json: cfg, proto: protoCfg}, nil
}
