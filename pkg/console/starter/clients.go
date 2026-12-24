package starter

import (
	// standard lib
	"time"

	// kube
	apiextensionsclient "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset"
	apiextensionsinformers "k8s.io/apiextensions-apiserver/pkg/client/informers/externalversions"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/dynamic/dynamicinformer"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	policyv1client "k8s.io/client-go/kubernetes/typed/policy/v1"
	"k8s.io/utils/clock"

	// openshift
	operatorv1 "github.com/openshift/api/operator/v1"
	"github.com/openshift/console-operator/pkg/api"

	telemetry "github.com/openshift/console-operator/pkg/console/telemetry"
	"github.com/openshift/library-go/pkg/operator/genericoperatorclient"
	"github.com/openshift/library-go/pkg/operator/v1helpers"

	// clients
	configclient "github.com/openshift/client-go/config/clientset/versioned"
	configinformers "github.com/openshift/client-go/config/informers/externalversions"

	authclient "github.com/openshift/client-go/oauth/clientset/versioned"

	operatorversionedclient "github.com/openshift/client-go/operator/clientset/versioned"
	operatorinformers "github.com/openshift/client-go/operator/informers/externalversions"

	routesclient "github.com/openshift/client-go/route/clientset/versioned"
	routesinformers "github.com/openshift/client-go/route/informers/externalversions"

	consolev1client "github.com/openshift/client-go/console/clientset/versioned"
	consoleinformers "github.com/openshift/client-go/console/informers/externalversions"
)

const resync = 10 * time.Minute

// operatorClients bundles every clientset and informer factory RunOperator
// needs, split by the API side each one talks to:
//
//   - config API (default: in-cluster): custom resources, cluster config,
//     status writes. Constructed from configAPI.
//   - deployment API (default: in-cluster): operand workloads in the operand
//     namespace. Constructed from deployAPI.
//
// With both kubeconfig flags unset both pairs are the controllerContext
// configs and the two kube client names alias one instance, so the default
// path cannot diverge between the two sides.
type operatorClients struct {
	// dualMode is true when the config and deployment APIs resolve to
	// different REST configs (exactly one flag set, or both set to different
	// files). It is a pointer comparison on the REST configs, so pointing a
	// flag at the same cluster the operator runs in still selects dual mode.
	dualMode bool

	// core kube clients, protobuf content type.
	// configKubeClient == deployKubeClient unless dualMode.
	configKubeClient kubernetes.Interface
	deployKubeClient kubernetes.Interface

	// config-side clients
	configClient         configclient.Interface
	operatorConfigClient operatorversionedclient.Interface
	consoleClient        consolev1client.Interface
	oauthClient          authclient.Interface
	dynamicClient        dynamic.Interface
	apiextensionsClient  apiextensionsclient.Interface
	operatorClient       v1helpers.OperatorClientWithFinalizers

	// deployment-side clients
	routesClient routesclient.Interface
	policyClient policyv1client.PolicyV1Interface

	// informer factories
	// operand namespace (openshift-console): deployment side
	kubeInformersNamespaced informers.SharedInformerFactory
	// openshift-config-managed, openshift-config,
	// openshift-console-operator (telemetry-config) and
	// openshift-monitoring (telemeter-client): config side
	kubeInformersManagedNamespaced        informers.SharedInformerFactory
	kubeInformersConfigNamespaced         informers.SharedInformerFactory
	kubeInformersOperatorConfigNamespaced informers.SharedInformerFactory
	kubeInformersMonitoringNamespaced     informers.SharedInformerFactory
	routesInformersNamespaced             routesinformers.SharedInformerFactory
	configInformers                       configinformers.SharedInformerFactory
	operatorConfigInformers               operatorinformers.SharedInformerFactory
	consoleInformers                      consoleinformers.SharedInformerFactory
	apiextensionsInformers                apiextensionsinformers.SharedInformerFactory
	dynamicInformers                      dynamicinformer.DynamicSharedInformerFactory
}

// buildClients constructs every client and informer factory for the two API
// sides. In single mode (both flags unset or resolving to the same configs)
// the kube clients alias one instance and every client is built from the
// controllerContext configs, exactly as RunOperator did before the split.
func buildClients(configAPI, deployAPI apiPair) (*operatorClients, error) {
	dualMode := configAPI.json != deployAPI.json

	// In single mode one shared clientset serves both names so the default
	// path stays structurally non-divergent; in dual mode each side gets its
	// own instance.
	deployKubeClient, err := kubernetes.NewForConfig(deployAPI.proto)
	if err != nil {
		return nil, err
	}
	configKubeClient := deployKubeClient
	if dualMode {
		configKubeClient, err = kubernetes.NewForConfig(configAPI.proto)
		if err != nil {
			return nil, err
		}
	}

	configClient, err := configclient.NewForConfig(configAPI.json)
	if err != nil {
		return nil, err
	}

	operatorConfigClient, err := operatorversionedclient.NewForConfig(configAPI.json)
	if err != nil {
		return nil, err
	}

	consoleClient, err := consolev1client.NewForConfig(configAPI.json)
	if err != nil {
		return nil, err
	}

	routesClient, err := routesclient.NewForConfig(deployAPI.proto)
	if err != nil {
		return nil, err
	}

	oauthClient, err := authclient.NewForConfig(configAPI.proto)
	if err != nil {
		return nil, err
	}

	dynamicClient, err := dynamic.NewForConfig(configAPI.json)
	if err != nil {
		return nil, err
	}

	apiextensionsClient, err := apiextensionsclient.NewForConfig(configAPI.json)
	if err != nil {
		return nil, err
	}

	policyClient, err := policyv1client.NewForConfig(deployAPI.json)
	if err != nil {
		return nil, err
	}

	kubeInformersNamespaced := informers.NewSharedInformerFactoryWithOptions(
		deployKubeClient,
		resync,
		informers.WithNamespace(api.OpenShiftConsoleNamespace),
	)

	kubeInformersManagedNamespaced := informers.NewSharedInformerFactoryWithOptions(
		configKubeClient,
		resync,
		informers.WithNamespace(api.OpenShiftConfigManagedNamespace),
	)

	kubeInformersConfigNamespaced := informers.NewSharedInformerFactoryWithOptions(
		configKubeClient,
		resync,
		informers.WithNamespace(api.OpenShiftConfigNamespace),
	)

	kubeInformersOperatorConfigNamespaced := informers.NewSharedInformerFactoryWithOptions(
		configKubeClient,
		resync,
		informers.WithNamespace(api.OpenShiftConsoleOperatorNamespace),
	)

	kubeInformersMonitoringNamespaced := informers.NewSharedInformerFactoryWithOptions(
		configKubeClient,
		resync,
		informers.WithNamespace(telemetry.TelemeterClientDeploymentNamespace),
	)

	//configs are all named "cluster", but our clusteroperator is named "console"
	configInformers := configinformers.NewSharedInformerFactoryWithOptions(
		configClient,
		resync,
	)

	operatorConfigInformers := operatorinformers.NewSharedInformerFactoryWithOptions(
		operatorConfigClient,
		resync,
	)

	routesInformersNamespaced := routesinformers.NewSharedInformerFactoryWithOptions(
		routesClient,
		resync,
		routesinformers.WithNamespace(api.TargetNamespace),
	)

	consoleInformers := consoleinformers.NewSharedInformerFactory(
		consoleClient,
		resync,
	)

	apiextensionsInformers := apiextensionsinformers.NewSharedInformerFactory(apiextensionsClient, resync)

	operatorClient, dynamicInformers, err := genericoperatorclient.NewClusterScopedOperatorClient(
		clock.RealClock{},
		configAPI.json,
		operatorv1.GroupVersion.WithResource("consoles"),
		operatorv1.GroupVersion.WithKind("Console"),
		extractStaticPodOperatorSpec,
		extractStaticPodOperatorStatus,
	)
	if err != nil {
		return nil, err
	}

	return &operatorClients{
		dualMode: dualMode,

		configKubeClient: configKubeClient,
		deployKubeClient: deployKubeClient,

		configClient:         configClient,
		operatorConfigClient: operatorConfigClient,
		consoleClient:        consoleClient,
		oauthClient:          oauthClient,
		dynamicClient:        dynamicClient,
		apiextensionsClient:  apiextensionsClient,
		operatorClient:       operatorClient,

		routesClient: routesClient,
		policyClient: policyClient,

		kubeInformersNamespaced:               kubeInformersNamespaced,
		kubeInformersManagedNamespaced:        kubeInformersManagedNamespaced,
		kubeInformersConfigNamespaced:         kubeInformersConfigNamespaced,
		kubeInformersOperatorConfigNamespaced: kubeInformersOperatorConfigNamespaced,
		kubeInformersMonitoringNamespaced:     kubeInformersMonitoringNamespaced,
		routesInformersNamespaced:             routesInformersNamespaced,
		configInformers:                       configInformers,
		operatorConfigInformers:               operatorConfigInformers,
		consoleInformers:                      consoleInformers,
		apiextensionsInformers:                apiextensionsInformers,
		dynamicInformers:                      dynamicInformers,
	}, nil
}
