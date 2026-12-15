package starter

import (
	"context"
	"fmt"
	"os"
	"syscall"
	"time"

	// kube
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/klog/v2"
	"k8s.io/utils/clock"

	// openshift
	configv1 "github.com/openshift/api/config/v1"
	"github.com/openshift/api/oauth"
	operatorv1 "github.com/openshift/api/operator/v1"
	"github.com/openshift/console-operator/pkg/api"

	consoleapiserver "github.com/openshift/console-operator/pkg/console/configobservation/apiserver"
	"github.com/openshift/console-operator/pkg/console/configobservation/configobservercontroller"
	"github.com/openshift/console-operator/pkg/console/controllers/clidownloads"
	"github.com/openshift/console-operator/pkg/console/controllers/clioidcclientstatus"
	"github.com/openshift/console-operator/pkg/console/controllers/downloadsdeployment"
	"github.com/openshift/console-operator/pkg/console/controllers/healthcheck"
	"github.com/openshift/console-operator/pkg/console/controllers/migration"
	"github.com/openshift/console-operator/pkg/console/controllers/oauthclients"
	"github.com/openshift/console-operator/pkg/console/controllers/oauthclientsecret"
	"github.com/openshift/console-operator/pkg/console/controllers/oidcsetup"
	pdb "github.com/openshift/console-operator/pkg/console/controllers/poddisruptionbudget"
	"github.com/openshift/console-operator/pkg/console/controllers/route"
	"github.com/openshift/console-operator/pkg/console/controllers/service"
	"github.com/openshift/console-operator/pkg/console/controllers/serviceaccounts"
	"github.com/openshift/console-operator/pkg/console/controllers/storageversionmigration"
	upgradenotification "github.com/openshift/console-operator/pkg/console/controllers/upgradenotification"
	"github.com/openshift/console-operator/pkg/console/controllers/util"
	subresourceutil "github.com/openshift/console-operator/pkg/console/subresource/util"
	"github.com/openshift/library-go/pkg/controller/controllercmd"
	"github.com/openshift/library-go/pkg/operator/configobserver/featuregates"
	"github.com/openshift/library-go/pkg/operator/managementstatecontroller"
	"github.com/openshift/library-go/pkg/operator/resourcesynccontroller"
	"github.com/openshift/library-go/pkg/operator/staleconditions"
	"github.com/openshift/library-go/pkg/operator/status"
	"github.com/openshift/library-go/pkg/operator/unsupportedconfigoverridescontroller"
	"github.com/openshift/library-go/pkg/operator/v1helpers"

	// clients
	configclient "github.com/openshift/client-go/config/clientset/versioned"

	applyoperatorv1 "github.com/openshift/client-go/operator/applyconfigurations/operator/v1"

	"github.com/go-test/deep"
	consoleoperator "github.com/openshift/console-operator/pkg/console/operator"
	"github.com/openshift/library-go/pkg/operator/loglevel"
)

const (
	clusterRoleResource    = "clusterroles"
	namespaceResource      = "namespaces"
	configMapResource      = "configmaps"
	consoleResource        = "consoles"
	infrastructureResource = "infrastructures"
	proxyResource          = "proxies"
	oauthResource          = "oauths"
	oauthClientResource    = "oauthclients"
	consolePluginResource  = "consoleplugins"
)

// tlsGroupPreferencesFeatureGate gates observation of servingInfo.tlsGroups.
// Defined locally until the openshift/api features package is vendored.
const tlsGroupPreferencesFeatureGate configv1.FeatureGateName = "TLSGroupPreferences"

func RunOperator(ctx context.Context, controllerContext *controllercmd.ControllerContext, options DualAPIOptions) error {

	configAPI, deployAPI, err := resolveAPIs(controllerContext, options)
	if err != nil {
		return err
	}

	cl, err := buildClients(configAPI, deployAPI)
	if err != nil {
		return err
	}

	// In dual mode the operand objects are applied to a different cluster
	// than the one hosting the Console CR: the CR's UID is meaningless there
	// and the deployment cluster's garbage collector would treat the
	// dependents as orphans to delete, so operand objects carry no owner
	// references.
	subresourceutil.SetOwnerRefsEnabled(!cl.dualMode)

	recorder := controllerContext.EventRecorder

	versionGetter := status.NewVersionGetter()

	resourceSyncerInformers, resourceSyncer := getResourceSyncer(controllerContext, cl.configKubeClient, cl.deployKubeClient, cl.dualMode, cl.operatorClient)

	oauthClientsSwitchedInformer := util.NewSwitchedInformer(ctx,
		cl.oauthClient,
		resync,
		cl.configInformers.Config().V1().Authentications(),
		recorder,
	)

	err = startStaticResourceSyncing(resourceSyncer)
	if err != nil {
		return err
	}

	desiredVersion := status.VersionForOperatorFromEnv()
	missingVersion := "0.0.1-snapshot"

	featureGateAccessor := featuregates.NewFeatureGateAccess(
		desiredVersion, missingVersion,
		cl.configInformers.Config().V1().ClusterVersions(),
		cl.configInformers.Config().V1().FeatureGates(),
		controllerContext.EventRecorder,
	)

	cl.configInformers.Start(ctx.Done())
	go featureGateAccessor.Run(ctx)

	select {
	case <-featureGateAccessor.InitialFeatureGatesObserved():
		featureGates, _ := featureGateAccessor.CurrentFeatureGates()
		klog.Infof("FeatureGates initialized: knownFeatureGates=%v", featureGates.KnownFeatures())
	case <-time.After(1 * time.Minute):
		klog.Errorf("timed out waiting for FeatureGate detection")
		return fmt.Errorf("timed out waiting for FeatureGate detection")
	}

	featureGates, err := featureGateAccessor.CurrentFeatureGates()
	if err != nil {
		return err
	}

	infrastructureConfig, err := cl.configClient.ConfigV1().Infrastructures().Get(ctx, api.ConfigResourceName, metav1.GetOptions{})
	if err != nil {
		return err
	}
	clusterVersionConfig, err := cl.configClient.ConfigV1().ClusterVersions().Get(ctx, api.VersionResourceName, metav1.GetOptions{})
	if err != nil {
		return err
	}
	ingressDisabled := util.IsExternalControlPlaneWithIngressDisabled(infrastructureConfig, clusterVersionConfig)
	if ingressDisabled {
		klog.Info("Ingress capability is disabled in external control plane topology, skipping route and health check controllers")
		// in dual mode the route controllers stay disabled regardless, so
		// there is nothing to restart for when ingress becomes enabled
		if !cl.dualMode {
			pollAndCallOnIngressEnabled(ctx, cl.configClient, time.Minute*5, func() {
				klog.Info("Ingress capability has been enabled, restarting to start route and health check controllers")
				syscall.Kill(syscall.Getpid(), syscall.SIGINT)
			})
		}
	}

	// TODO: rearrange these into informer,client pairs, NOT separated.
	consoleOperator := consoleoperator.NewConsoleOperator(
		ctx,
		// top level config
		cl.configClient.ConfigV1(),
		cl.configInformers,
		cl.dynamicClient,
		cl.dynamicInformers,
		// operator
		cl.operatorClient,
		cl.operatorConfigClient.OperatorV1(),
		cl.operatorConfigInformers.Operator().V1().Consoles(), // OperatorConfig
		// core resources
		cl.deployKubeClient.CoreV1(),           // Secrets, ConfigMaps, Service
		cl.kubeInformersNamespaced.Core().V1(), // Secrets, ConfigMaps, Service
		// config-side core resources
		cl.configKubeClient.CoreV1(),                         // public-console-config writes
		cl.kubeInformersConfigNamespaced.Core().V1().Nodes(), // Nodes
		// deployments
		cl.deployKubeClient.AppsV1(),
		cl.kubeInformersNamespaced.Apps().V1().Deployments(), // Deployments
		cl.kubeInformersMonitoringNamespaced.Apps().V1().Deployments(),
		// oauth
		oauthClientsSwitchedInformer,
		// routes
		cl.routesClient.RouteV1(),
		cl.routesInformersNamespaced.Route().V1().Routes(), // Route
		// plugins
		cl.consoleInformers.Console().V1().ConsolePlugins(),
		// openshift
		cl.kubeInformersOperatorConfigNamespaced.Core().V1().ConfigMaps(), // openshift-console-operator configMaps
		cl.kubeInformersConfigNamespaced.Core().V1().ConfigMaps(),         // openshift-config configMaps
		cl.kubeInformersConfigNamespaced.Core().V1().Secrets(),            // openshift-config secrets
		// openshift managed
		cl.kubeInformersManagedNamespaced.Core().V1(), // Managed ConfigMaps
		// event handling
		versionGetter,
		recorder,
		resourceSyncer,
	)

	oauthClientController := oauthclients.NewOAuthClientsController(
		cl.operatorClient,
		cl.oauthClient,
		cl.configInformers.Config().V1().Authentications(),
		cl.operatorConfigInformers.Operator().V1().Consoles(),
		cl.routesInformersNamespaced.Route().V1().Routes(),
		cl.configInformers.Config().V1().Ingresses(),
		cl.configInformers.Config().V1().Infrastructures(),
		cl.configInformers.Config().V1().ClusterVersions(),
		cl.kubeInformersNamespaced.Core().V1().Secrets(),
		oauthClientsSwitchedInformer,
		recorder,
	)

	oauthClientSecretController := oauthclientsecret.NewOAuthClientSecretController(
		cl.operatorClient,
		cl.deployKubeClient.CoreV1(),
		cl.configInformers.Config().V1().Authentications(),
		cl.operatorConfigInformers.Operator().V1().Consoles(),
		cl.kubeInformersConfigNamespaced.Core().V1().Secrets(),
		cl.kubeInformersNamespaced.Core().V1().Secrets(),
		recorder,
	)

	externalOIDCEnabled := featureGates.Enabled("ExternalOIDC")
	// The oidcsetup controller copies the OIDC provider CA from a config
	// namespace into the operand namespace through
	// resourceapply.SyncPartialConfigMap, which does a live Get on the source
	// namespace. In dual mode a namespace-routing getter keeps the source
	// read on the config API and the target apply on the deployment API; in
	// single mode the shared client is passed through unchanged.
	oidcConfigMapClient := corev1client.ConfigMapsGetter(cl.deployKubeClient.CoreV1())
	if cl.dualMode {
		oidcConfigMapClient = routingConfigMapsGetter{
			config: cl.configKubeClient.CoreV1(),
			deploy: cl.deployKubeClient.CoreV1(),
		}
	}
	oidcSetupController := oidcsetup.NewOIDCSetupController(
		cl.operatorClient,
		oidcConfigMapClient,
		cl.configInformers.Config().V1().Authentications(),
		cl.configClient.ConfigV1().Authentications(),
		cl.operatorConfigInformers.Operator().V1().Consoles(),
		cl.kubeInformersConfigNamespaced.Core().V1().ConfigMaps(),
		cl.kubeInformersNamespaced.Core().V1().Secrets(),
		cl.kubeInformersNamespaced.Core().V1().ConfigMaps(),
		cl.kubeInformersNamespaced.Apps().V1().Deployments(),
		externalOIDCEnabled,
		recorder,
	)

	cliOIDCClientStatusController := clioidcclientstatus.NewCLIOIDCClientStatusController(
		cl.operatorClient,
		cl.configInformers.Config().V1().Authentications(),
		cl.configClient.ConfigV1().Authentications(),
		cl.operatorConfigInformers.Operator().V1().Consoles(),
		externalOIDCEnabled,
		recorder,
	)

	consoleServiceAccountController := serviceaccounts.NewServiceAccountSyncController(
		// clients
		cl.operatorClient,
		cl.configInformers,
		// operator
		cl.operatorConfigInformers.Operator().V1().Consoles(),

		cl.deployKubeClient.CoreV1(),                             // ServiceAccount
		cl.kubeInformersNamespaced.Core().V1().ServiceAccounts(), // ServiceAccount

		recorder,
		api.OpenShiftConsoleServiceAccountName,
		api.OpenShiftConsoleName, // controller name
	)

	downloadsServiceAccountController := serviceaccounts.NewServiceAccountSyncController(
		// clients
		cl.operatorClient,
		cl.configInformers,
		// operator
		cl.operatorConfigInformers.Operator().V1().Consoles(),

		cl.deployKubeClient.CoreV1(),                             // ServiceAccount
		cl.kubeInformersNamespaced.Core().V1().ServiceAccounts(), // ServiceAccount

		recorder,

		api.OpenShiftConsoleDownloadsServiceAccountName,
		api.DownloadsResourceName,
	)

	downloadsDeploymentController := downloadsdeployment.NewDownloadsDeploymentSyncController(
		// clients
		cl.operatorClient,
		cl.configInformers,
		// operator
		cl.operatorConfigInformers.Operator().V1().Consoles(),

		cl.deployKubeClient.AppsV1(),                         // Deployments
		cl.kubeInformersNamespaced.Apps().V1().Deployments(), // Deployments

		recorder,
	)

	cliDownloadsController := clidownloads.NewCLIDownloadsSyncController(
		// top level config
		cl.configClient.ConfigV1(),
		// clients
		cl.operatorClient,
		cl.consoleClient.ConsoleV1().ConsoleCLIDownloads(),
		// informers
		cl.operatorConfigInformers.Operator().V1().Consoles(), // OperatorConfig
		cl.configInformers, // Config
		cl.consoleInformers.Console().V1().ConsoleCLIDownloads(), // ConsoleCliDownloads
		cl.routesInformersNamespaced.Route().V1().Routes(),       // Routes
		// events
		recorder,
	)

	consoleServiceController := service.NewServiceSyncController(
		api.OpenShiftConsoleServiceName,
		// top level config
		cl.configClient.ConfigV1(),
		cl.configInformers,
		// clients
		cl.operatorClient,
		cl.deployKubeClient.CoreV1(), // only needs to interact with the service resource
		// informers
		cl.operatorConfigInformers.Operator().V1().Consoles(), // OperatorConfig
		cl.kubeInformersNamespaced.Core().V1().Services(),     // Services
		// events
		recorder,
	)

	downloadsServiceController := service.NewServiceSyncController(
		api.DownloadsResourceName,
		// top level config
		cl.configClient.ConfigV1(),
		cl.configInformers,
		cl.operatorClient,
		// clients
		cl.deployKubeClient.CoreV1(), // only needs to interact with the service resource
		// informers
		cl.operatorConfigInformers.Operator().V1().Consoles(), // OperatorConfig
		cl.kubeInformersNamespaced.Core().V1().Services(),     // Services
		// events
		recorder,
	)

	var consoleRouteController, downloadsRouteController interface {
		Run(ctx context.Context, workers int)
	}
	var consoleRouteHealthCheckController interface {
		Run(ctx context.Context, workers int)
	}
	// dual-API mode: the deployer of the deployment cluster owns Routes, and
	// route hostnames and certificates derive from config-side Ingress and
	// IngressController objects, which would produce wrong routes and a
	// failing health check on the deployment cluster
	skipRouteControllers := ingressDisabled || cl.dualMode
	if cl.dualMode {
		klog.Info("dual-API mode: route and health-check controllers are disabled, the deployment cluster's operator owns Routes")
	}
	if !skipRouteControllers {
		consoleRouteController = route.NewRouteSyncController(
			api.OpenShiftConsoleRouteName,
			// enable health check for console route
			true,
			// top level config
			cl.configInformers,
			// clients
			cl.operatorClient,
			cl.routesClient.RouteV1(),
			// route
			cl.operatorConfigInformers.Operator().V1().Consoles(),
			cl.operatorConfigInformers.Operator().V1().IngressControllers(),
			cl.kubeInformersConfigNamespaced.Core().V1().Secrets(), // `openshift-config` namespace informers
			cl.routesInformersNamespaced.Route().V1().Routes(),
			// events
			recorder,
		)

		downloadsRouteController = route.NewRouteSyncController(
			api.OpenShiftConsoleDownloadsRouteName,
			// disable health check for console route
			false,
			// top level config
			cl.configInformers,
			// clients
			cl.operatorClient,
			cl.routesClient.RouteV1(),
			// route
			cl.operatorConfigInformers.Operator().V1().Consoles(),
			cl.operatorConfigInformers.Operator().V1().IngressControllers(),
			cl.kubeInformersConfigNamespaced.Core().V1().Secrets(), // `openshift-config` namespace informers
			cl.routesInformersNamespaced.Route().V1().Routes(),
			// events
			recorder,
		)

		consoleRouteHealthCheckController = healthcheck.NewHealthCheckController(
			// top level config
			cl.configClient.ConfigV1(),
			// clients
			cl.operatorClient,
			// route
			cl.operatorConfigInformers.Operator().V1().Consoles(),
			cl.configInformers,                     // Config
			cl.kubeInformersNamespaced.Core().V1(), // `openshift-console` namespace informers
			cl.routesInformersNamespaced.Route().V1().Routes(),
			// events
			recorder,
		)
	}

	upgradeNotificationController := upgradenotification.NewUpgradeNotificationController(
		// top level config
		cl.configInformers,
		// clients
		cl.operatorClient,
		cl.operatorConfigInformers.Operator().V1().Consoles(),
		cl.consoleClient.ConsoleV1().ConsoleNotifications(),
		//events
		recorder,
	)

	versionRecorder := status.NewVersionGetter()
	versionRecorder.SetVersion("operator", os.Getenv("OPERATOR_IMAGE_VERSION"))

	clusterOperatorStatus := status.NewClusterOperatorStatusController(
		api.ClusterOperatorName,
		[]configv1.ObjectReference{
			{Group: operatorv1.GroupName, Resource: consoleResource, Name: api.ConfigResourceName},
			{Group: configv1.GroupName, Resource: consoleResource, Name: api.ConfigResourceName},
			{Group: configv1.GroupName, Resource: infrastructureResource, Name: api.ConfigResourceName},
			{Group: configv1.GroupName, Resource: proxyResource, Name: api.ConfigResourceName},
			{Group: configv1.GroupName, Resource: oauthResource, Name: api.ConfigResourceName},
			{Group: corev1.GroupName, Resource: namespaceResource, Name: api.OpenShiftConsoleOperatorNamespace},
			{Group: corev1.GroupName, Resource: namespaceResource, Name: api.OpenShiftConsoleNamespace},
			{Group: corev1.GroupName, Resource: configMapResource, Name: api.OpenShiftConsolePublicConfigMapName, Namespace: api.OpenShiftConfigManagedNamespace},
			{Group: rbacv1.GroupName, Resource: clusterRoleResource, Name: api.OpenShiftConsoleOperator},
			{Group: rbacv1.GroupName, Resource: clusterRoleResource, Name: api.OpenShiftConsoleName},
			{Group: rbacv1.GroupName, Resource: clusterRoleResource, Name: api.HelmChartreposViewerRoleName},
			{Group: rbacv1.GroupName, Resource: clusterRoleResource, Name: api.ProjectHelmChartrepositoryEditorRoleName},
			{Group: rbacv1.GroupName, Resource: clusterRoleResource, Name: api.ConsoleExtensionsReaderRoleName},
		},
		// clusteroperator client
		cl.configClient.ConfigV1(),
		// cluster operator informer
		cl.configInformers.Config().V1().ClusterOperators(),
		// operator client
		cl.operatorClient,
		versionRecorder,
		controllerContext.EventRecorder,
		clock.RealClock{},
	)

	// Show all ConsolePlugin instances as related objects
	// Show all namespaces that are used by ConsolePlugin Backend Service as related objects
	// Show all namespaces that are used by Proxy Service configs as related objects
	// Deduplicate related objects
	clusterOperatorStatus.WithRelatedObjectsFunc(func() (bool, []configv1.ObjectReference) {
		relatedObjects := []configv1.ObjectReference{}
		consolePlugins, err := cl.consoleClient.ConsoleV1().ConsolePlugins().List(ctx, metav1.ListOptions{})
		if err != nil {
			return false, nil
		}
		for _, plugin := range consolePlugins.Items {
			relatedObjects = append(relatedObjects, configv1.ObjectReference{
				Group:    "console.openshift.io",
				Resource: consolePluginResource,
				Name:     plugin.GetName(),
			})
			if plugin.Spec.Backend.Service != nil {
				ns := plugin.Spec.Backend.Service.Namespace
				relatedObjects = append(relatedObjects, configv1.ObjectReference{
					Group:    corev1.GroupName,
					Resource: namespaceResource,
					Name:     ns,
				})
			}
			for _, proxy := range plugin.Spec.Proxy {
				if proxy.Endpoint.Service != nil && proxy.Endpoint.Service.Namespace != "" {
					relatedObjects = append(relatedObjects, configv1.ObjectReference{
						Group:    corev1.GroupName,
						Resource: namespaceResource,
						Name:     proxy.Endpoint.Service.Namespace,
					})
				}
			}
		}

		authn, err := cl.configInformers.Config().V1().Authentications().Lister().Get("cluster")
		if err != nil {
			return false, nil
		}
		switch authn.Spec.Type {
		case "", configv1.AuthenticationTypeIntegratedOAuth:
			relatedObjects = append(relatedObjects, configv1.ObjectReference{
				Group:    oauth.GroupName,
				Resource: oauthClientResource,
				Name:     api.OAuthClientName})
		}

		return true, deduplicateObjectReferences(relatedObjects)
	})

	// NOTE: be sure to uncomment the .Run() below if using this
	staleConditions := []string{
		// If a condition is removed, we need to add it here for at least
		// one release to ensure the operator does not permanently wedge.
		// Please do something like the following:
		//
		// example: in 4.x.x we removed FooDegraded condition and can remove
		// this in 4.x+1:
		// "FooDegraded",
		//
		// in 4.8 we removed DonwloadsDeploymentSyncDegraded and can remove this in 4.9
		// "DonwloadsDeploymentSyncDegraded",
		// in 4.9 we replaced DefaultIngressCertValidation with OAuthServingCertValidation and can remove this in 4.10
		// "DefaultIngressCertValidation",
		// in 4.13 we are removing CustomRouteSync and DefaultRouteSync
		// we are need to backport the removal of these conditions all the way down to 4.10
		// since we only remove them in https://github.com/openshift/console-operator/pull/662
		// and its causing upgrade issues to the customers
		// in 4.20 we removed ODOConsoleCLIDownloads and can remove ODODownloadsSyncDegraded in 4.21
		"CustomRouteSyncDegraded",
		"CustomRouteSyncProgressing",
		"DefaultRouteSyncDegraded",
		"DefaultRouteSyncProgressing",
		"ODODownloadsSyncDegraded",
	}
	if cl.dualMode {
		// the health-check controller does not run in dual mode; without
		// this, a RouteHealth condition stored before the switch would keep
		// ClusterOperator/console Degraded forever
		staleConditions = append(staleConditions,
			"RouteHealthDegraded",
			"RouteHealthProgressing",
			"RouteHealthAvailable",
		)
	}
	staleConditionsController := staleconditions.NewRemoveStaleConditionsController(
		"RemoveStaleConditionsController",
		staleConditions,
		cl.operatorClient,
		controllerContext.EventRecorder,
	)

	// The migration cleanup controller deletes resources in the operator's
	// own namespace on the cluster the pod runs in. That cluster is not
	// necessarily reachable through the deployment kubeconfig, and the
	// dual-mode deployment Role does not cover the operator namespace, so it
	// keeps using the pod's own in-cluster config.
	migrationKubeClient, err := kubernetes.NewForConfig(controllerContext.ProtoKubeConfig)
	if err != nil {
		return err
	}

	migrationCleanupController := migration.NewMigrationCleanupController(
		migrationKubeClient,
		recorder,
	)

	consolePDBController := pdb.NewPodDisruptionBudgetController(
		api.OpenShiftConsoleName,
		// clients
		cl.operatorClient,
		cl.operatorConfigInformers.Operator().V1().Consoles(),
		cl.policyClient,
		// informers
		cl.kubeInformersNamespaced.Policy().V1().PodDisruptionBudgets(),
		//events
		recorder,
	)

	downloadsPDBController := pdb.NewPodDisruptionBudgetController(
		api.DownloadsResourceName,
		// clients
		cl.operatorClient,
		cl.operatorConfigInformers.Operator().V1().Consoles(),
		cl.policyClient,
		// informers
		cl.kubeInformersNamespaced.Policy().V1().PodDisruptionBudgets(),
		//events
		recorder,
	)

	// Create the StorageVersionMigration controller
	storageversionmigrationController := storageversionmigration.NewStorageVersionMigrationController(
		cl.operatorClient,
		cl.dynamicClient,
		cl.dynamicInformers,
		recorder,
	)

	configUpgradeableController := unsupportedconfigoverridescontroller.NewUnsupportedConfigOverridesController("UnsupportedConfigOverridesController", cl.operatorClient, controllerContext.EventRecorder)
	logLevelController := loglevel.NewClusterOperatorLoggingController(cl.operatorClient, controllerContext.EventRecorder)
	managementStateController := managementstatecontroller.NewOperatorManagementStateController(api.ClusterOperatorName, cl.operatorClient, controllerContext.EventRecorder)

	// Config observer watches APIServer and writes TLS config to Console CR's observedConfig.
	// tlsGroups is gated on the TLSGroupPreferences feature gate; FIPS mode is resolved once
	// here since it is an immutable property of the node's kernel.
	configObserver := configobservercontroller.NewConfigObserver(
		cl.operatorClient,
		cl.configInformers,
		resourceSyncer,
		recorder,
		featureGates.Enabled(tlsGroupPreferencesFeatureGate),
		consoleapiserver.IsFIPSEnabled(),
	)

	for _, informer := range []interface {
		Start(stopCh <-chan struct{})
	}{
		cl.apiextensionsInformers,
		cl.configInformers,
		cl.kubeInformersNamespaced,
		cl.kubeInformersConfigNamespaced,
		cl.kubeInformersManagedNamespaced,
		cl.kubeInformersMonitoringNamespaced,
		cl.kubeInformersOperatorConfigNamespaced,
		resourceSyncerInformers,
		cl.operatorConfigInformers,
		cl.consoleInformers,
		cl.routesInformersNamespaced,
		cl.dynamicInformers,
		oauthClientsSwitchedInformer,
	} {
		informer.Start(ctx.Done())
	}

	controllers := []interface {
		Run(ctx context.Context, workers int)
	}{
		migrationCleanupController,
		resourceSyncer,
		clusterOperatorStatus,
		logLevelController,
		managementStateController,
		configUpgradeableController,
		configObserver,
		consoleServiceAccountController,
		downloadsServiceAccountController,
		consoleServiceController,
		downloadsServiceController,
		consoleOperator,
		cliDownloadsController,
		downloadsDeploymentController,
		consolePDBController,
		downloadsPDBController,
		oauthClientController,
		oauthClientSecretController,
		oidcSetupController,
		cliOIDCClientStatusController,
		upgradeNotificationController,
		staleConditionsController,
		storageversionmigrationController,
	}
	if !skipRouteControllers {
		controllers = append(controllers,
			consoleRouteController,
			downloadsRouteController,
			consoleRouteHealthCheckController,
		)
	}
	for _, controller := range controllers {
		go controller.Run(ctx, 1)
	}

	<-ctx.Done()
	return fmt.Errorf("stopped")
}

// startResourceSyncing should start syncing process of all secrets and configmaps that need to be synced.
func startStaticResourceSyncing(resourceSyncer *resourcesynccontroller.ResourceSyncController) error {
	// sync: 'oauth-serving-cert' configmap
	// from: 'openshift-config-managed' namespace
	// to:   'openshift-console' namespace
	err := resourceSyncer.SyncConfigMap(
		resourcesynccontroller.ResourceLocation{Name: api.OAuthServingCertConfigMapName, Namespace: api.OpenShiftConsoleNamespace},
		resourcesynccontroller.ResourceLocation{Name: api.OAuthServingCertConfigMapName, Namespace: api.OpenShiftConfigManagedNamespace},
	)
	if err != nil {
		return err
	}

	// sync: 'default-ingress-cert' configmap
	// from: 'openshift-config-managed' namespace
	// to:   'openshift-console' namespace
	return resourceSyncer.SyncConfigMap(
		resourcesynccontroller.ResourceLocation{Name: api.DefaultIngressCertConfigMapName, Namespace: api.OpenShiftConsoleNamespace},
		resourcesynccontroller.ResourceLocation{Name: api.DefaultIngressCertConfigMapName, Namespace: api.OpenShiftConfigManagedNamespace},
	)
}

func getResourceSyncer(controllerContext *controllercmd.ControllerContext, configKubeClient, deployKubeClient kubernetes.Interface, dualMode bool, operatorClient v1helpers.OperatorClient) (v1helpers.KubeInformersForNamespaces, *resourcesynccontroller.ResourceSyncController) {
	if !dualMode {
		// single mode: unchanged construction; configKubeClient and
		// deployKubeClient alias one instance here
		resourceSyncerInformers := v1helpers.NewKubeInformersForNamespaces(
			deployKubeClient,
			api.OpenShiftConfigNamespace,
			api.OpenShiftConsoleNamespace,
			api.OpenShiftConfigManagedNamespace,
		)
		resourceSyncer := resourcesynccontroller.NewResourceSyncController(
			"console",
			operatorClient,
			resourceSyncerInformers,
			v1helpers.CachedSecretGetter(deployKubeClient.CoreV1(), resourceSyncerInformers),
			v1helpers.CachedConfigMapGetter(deployKubeClient.CoreV1(), resourceSyncerInformers),
			controllerContext.EventRecorder,
		)
		return resourceSyncerInformers, resourceSyncer
	}

	// dual mode: the sync rules copy resources from config namespaces into
	// the operand namespace, so the informer map reads each namespace from
	// the API that owns it while the deployment client carries the writes
	resourceSyncerInformers := mixedKubeInformersForNamespaces{
		api.OpenShiftConfigNamespace: informers.NewSharedInformerFactoryWithOptions(
			configKubeClient,
			resync,
			informers.WithNamespace(api.OpenShiftConfigNamespace),
		),
		api.OpenShiftConfigManagedNamespace: informers.NewSharedInformerFactoryWithOptions(
			configKubeClient,
			resync,
			informers.WithNamespace(api.OpenShiftConfigManagedNamespace),
		),
		api.OpenShiftConsoleNamespace: informers.NewSharedInformerFactoryWithOptions(
			deployKubeClient,
			resync,
			informers.WithNamespace(api.OpenShiftConsoleNamespace),
		),
	}
	resourceSyncer := resourcesynccontroller.NewResourceSyncController(
		"console",
		operatorClient,
		resourceSyncerInformers,
		v1helpers.CachedSecretGetter(deployKubeClient.CoreV1(), resourceSyncerInformers),
		v1helpers.CachedConfigMapGetter(deployKubeClient.CoreV1(), resourceSyncerInformers),
		controllerContext.EventRecorder,
	)
	return resourceSyncerInformers, resourceSyncer
}

func pollAndCallOnIngressEnabled(ctx context.Context, configClient configclient.Interface, interval time.Duration, onIngressEnabled func()) {
	go func() {
		err := wait.PollUntilContextCancel(ctx, interval, false, func(ctx context.Context) (done bool, err error) {
			infrastructureConfig, err := configClient.ConfigV1().Infrastructures().Get(ctx, api.ConfigResourceName, metav1.GetOptions{})
			if err != nil {
				klog.Errorf("failed to check infrastructure config for ingress capability, retrying: %v", err)
				return false, nil
			}
			clusterVersionConfig, err := configClient.ConfigV1().ClusterVersions().Get(ctx, api.VersionResourceName, metav1.GetOptions{})
			if err != nil {
				klog.Errorf("failed to check cluster version for ingress capability, retrying: %v", err)
				return false, nil
			}
			ingressEnabled := !util.IsExternalControlPlaneWithIngressDisabled(infrastructureConfig, clusterVersionConfig)
			return ingressEnabled, nil
		})

		if err != nil {
			return
		}

		onIngressEnabled()
	}()
}

func extractStaticPodOperatorSpec(obj *unstructured.Unstructured, fieldManager string) (*applyoperatorv1.OperatorSpecApplyConfiguration, error) {
	castObj := &operatorv1.Console{}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, castObj); err != nil {
		return nil, fmt.Errorf("unable to convert to Console: %w", err)
	}

	ret, err := applyoperatorv1.ExtractConsole(castObj, fieldManager)
	if err != nil {
		return nil, fmt.Errorf("unable to extract fields for %q: %w", fieldManager, err)
	}
	if ret.Spec == nil {
		return nil, nil
	}
	return &ret.Spec.OperatorSpecApplyConfiguration, nil
}

func extractStaticPodOperatorStatus(obj *unstructured.Unstructured, fieldManager string) (*applyoperatorv1.OperatorStatusApplyConfiguration, error) {
	castObj := &operatorv1.Console{}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, castObj); err != nil {
		return nil, fmt.Errorf("unable to convert to Console: %w", err)
	}
	ret, err := applyoperatorv1.ExtractConsoleStatus(castObj, fieldManager)
	if err != nil {
		return nil, fmt.Errorf("unable to extract fields for %q: %w", fieldManager, err)
	}

	if ret.Status == nil {
		return nil, nil
	}
	return &ret.Status.OperatorStatusApplyConfiguration, nil
}

func deduplicateObjectReferences(objs []configv1.ObjectReference) []configv1.ObjectReference {
	result := make([]configv1.ObjectReference, 0, len(objs))
	for _, obj := range objs {
		duplicate := false
		for _, existing := range result {
			if len(deep.Equal(obj, existing)) == 0 {
				duplicate = true
				break
			}
		}
		if !duplicate {
			result = append(result, obj)
		}
	}
	return result
}
