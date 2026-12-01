package oidcsetup

import (
	"context"
	"fmt"
	"time"

	configv1client "github.com/openshift/client-go/config/clientset/versioned/typed/config/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/wait"
	appsv1informers "k8s.io/client-go/informers/apps/v1"
	corev1informers "k8s.io/client-go/informers/core/v1"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"
	appsv1listers "k8s.io/client-go/listers/apps/v1"
	corev1listers "k8s.io/client-go/listers/core/v1"
	"k8s.io/klog/v2"

	configv1 "github.com/openshift/api/config/v1"
	operatorv1 "github.com/openshift/api/operator/v1"
	configv1informers "github.com/openshift/client-go/config/informers/externalversions/config/v1"
	configv1listers "github.com/openshift/client-go/config/listers/config/v1"
	operatorv1informers "github.com/openshift/client-go/operator/informers/externalversions/operator/v1"
	operatorv1listers "github.com/openshift/client-go/operator/listers/operator/v1"
	"github.com/openshift/console-operator/pkg/api"
	"github.com/openshift/console-operator/pkg/console/status"
	"github.com/openshift/library-go/pkg/controller/factory"
	"github.com/openshift/library-go/pkg/operator/events"
	"github.com/openshift/library-go/pkg/operator/resource/resourceapply"
	"github.com/openshift/library-go/pkg/operator/v1helpers"

	authnsub "github.com/openshift/console-operator/pkg/console/subresource/authentication"
	deploymentsub "github.com/openshift/console-operator/pkg/console/subresource/deployment"
	utilsub "github.com/openshift/console-operator/pkg/console/subresource/util"
)

// oidcSetupController:
//
//	writes:
//	- authentication.config.openshift.io/cluster .status.oidcClients:
//		- componentName=console
//		- componentNamespace=openshift-console
//		- currentOIDCClients
//		- conditions:
//			- Available
//			- Progressing
//			- Degraded
//	- consoles.operator.openshift.io/cluster .status.conditions:
//		- type=OIDCClientConfigProgressing
//		- type=OIDCClientConfigDegraded
//		- type=AuthStatusHandlerProgressing
//		- type=AuthStatusHandlerDegraded
type oidcSetupController struct {
	operatorClient  v1helpers.OperatorClient
	configMapClient corev1client.ConfigMapsGetter

	authnLister               configv1listers.AuthenticationLister
	consoleOperatorLister     operatorv1listers.ConsoleLister
	configConfigMapLister     corev1listers.ConfigMapLister
	targetNSSecretsLister     corev1listers.SecretLister
	targetNSConfigMapLister   corev1listers.ConfigMapLister
	targetNSDeploymentsLister appsv1listers.DeploymentLister

	externalOIDCFeatureEnabled bool

	authStatusHandler *status.AuthStatusHandler
}

func NewOIDCSetupController(
	operatorClient v1helpers.OperatorClient,
	configMapClient corev1client.ConfigMapsGetter,
	authnInformer configv1informers.AuthenticationInformer,
	authenticationClient configv1client.AuthenticationInterface,
	consoleOperatorInformer operatorv1informers.ConsoleInformer,
	configConfigMapInformer corev1informers.ConfigMapInformer,
	targetNSsecretsInformer corev1informers.SecretInformer,
	targetNSConfigMapInformer corev1informers.ConfigMapInformer,
	targetNSDeploymentsInformer appsv1informers.DeploymentInformer,
	externalOIDCFeatureEnabled bool,
	recorder events.Recorder,
) factory.Controller {
	c := &oidcSetupController{
		operatorClient:  operatorClient,
		configMapClient: configMapClient,

		authnLister:               authnInformer.Lister(),
		consoleOperatorLister:     consoleOperatorInformer.Lister(),
		configConfigMapLister:     configConfigMapInformer.Lister(),
		targetNSSecretsLister:     targetNSsecretsInformer.Lister(),
		targetNSDeploymentsLister: targetNSDeploymentsInformer.Lister(),
		targetNSConfigMapLister:   targetNSConfigMapInformer.Lister(),

		externalOIDCFeatureEnabled: externalOIDCFeatureEnabled,

		authStatusHandler: status.NewAuthStatusHandler(authenticationClient, api.OpenShiftConsoleName, api.TargetNamespace, api.OpenShiftConsoleOperator),
	}
	return factory.New().
		WithSync(c.sync).
		ResyncEvery(wait.Jitter(time.Minute, 1.0)).
		WithInformers(
			authnInformer.Informer(),
			configConfigMapInformer.Informer(),
			consoleOperatorInformer.Informer(),
			targetNSsecretsInformer.Informer(),
			targetNSDeploymentsInformer.Informer(),
			targetNSConfigMapInformer.Informer(),
		).
		ToController("OIDCSetupController", recorder.WithComponentSuffix("oidc-setup-controller"))
}

func (c *oidcSetupController) sync(ctx context.Context, syncCtx factory.SyncContext) error {
	statusHandler := status.NewStatusHandler(c.operatorClient)

	if shouldSync, err := c.handleManaged(); err != nil {
		return err
	} else if !shouldSync {
		return nil
	}

	// we assume API validation won't allow authentication/cluster 'spec.type=OIDC'
	// if the OIDC feature gate is not enabled
	if !c.externalOIDCFeatureEnabled {
		// reset all conditions set by this controller
		statusHandler.AddConditions(status.HandleProgressingOrDegraded("OIDCClientConfig", "", nil))
		statusHandler.AddConditions(status.HandleProgressingOrDegraded("AuthStatusHandler", "", nil))
		return statusHandler.FlushAndReturn(ctx, nil)
	}

	authnConfig, err := c.authnLister.Get(api.ConfigResourceName)
	if err != nil {
		return err
	}

	operatorConfig, err := c.consoleOperatorLister.Get("cluster")
	if err != nil {
		return err
	}

	if authnConfig.Spec.Type != configv1.AuthenticationTypeOIDC {
		// If the authentication type is not "OIDC", set the CurrentOIDCClient
		// on the authStatusHandler to an empty string. This is necessary during a
		// scenario where the authentication type goes from OIDC to non-OIDC because
		// the CurrentOIDCClient would have been set while the authentication type was OIDC.
		// If the CurrentOIDCClient value isn't reset on this transition the authStatusHandler
		// will think OIDC is still configured and attempt to update the OIDC client in the
		// status to have an empty providerName and issuerURL, violating the validations
		// on the Authentication CRD as seen in https://issues.redhat.com/browse/OCPBUGS-44953
		c.authStatusHandler.WithCurrentOIDCClient("")

		applyErr := c.authStatusHandler.Apply(ctx, authnConfig)
		statusHandler.AddConditions(status.HandleProgressingOrDegraded("AuthStatusHandler", "FailedApply", applyErr))

		// reset the other condition set by this controller
		statusHandler.AddConditions(status.HandleProgressingOrDegraded("OIDCClientConfig", "", nil))
		return statusHandler.FlushAndReturn(ctx, applyErr)
	}

	// we need to keep track of errors during the sync so that we can requeue
	// if any occur
	var errs []error
	syncErr := c.syncAuthTypeOIDC(ctx, authnConfig, operatorConfig, syncCtx.Recorder())
	statusHandler.AddConditions(
		status.HandleProgressingOrDegraded(
			"OIDCClientConfig", "OIDCConfigSyncFailed",
			syncErr,
		),
	)
	if syncErr != nil {
		errs = append(errs, syncErr)
	}

	applyErr := c.authStatusHandler.Apply(ctx, authnConfig)
	statusHandler.AddConditions(status.HandleProgressingOrDegraded("AuthStatusHandler", "FailedApply", applyErr))
	if applyErr != nil {
		errs = append(errs, applyErr)
	}

	if len(errs) > 0 {
		return statusHandler.FlushAndReturn(ctx, factory.SyntheticRequeueError)
	}
	return statusHandler.FlushAndReturn(ctx, nil)
}

// oidcOwnerRefs builds the owner references for the copied CA configmap.
// In single mode it is the Console owner reference. In dual-API mode
// (OwnerRefFrom returns nil) any references already on the target are
// marked for removal (UID + "-"), because the vendored
// SyncPartialConfigMap/ApplyConfigMap merge keeps existing references when
// the desired list is empty — a stale Console reference would otherwise
// stay on the target and make the deployment cluster's garbage collector
// eligible to delete it.
func oidcOwnerRefs(operatorConfig *operatorv1.Console, existingTarget *corev1.ConfigMap) []metav1.OwnerReference {
	if ownerRef := utilsub.OwnerRefFrom(operatorConfig); ownerRef != nil {
		return []metav1.OwnerReference{*ownerRef}
	}
	if existingTarget == nil {
		return nil
	}
	var removalRefs []metav1.OwnerReference
	for _, oR := range existingTarget.OwnerReferences {
		removalRef := oR.DeepCopy()
		removalRef.UID = removalRef.UID + "-"
		removalRefs = append(removalRefs, *removalRef)
	}
	return removalRefs
}

func (c *oidcSetupController) syncAuthTypeOIDC(ctx context.Context, authnConfig *configv1.Authentication, operatorConfig *operatorv1.Console, recorder events.Recorder) error {
	oidcProvider, clientConfig := authnsub.GetOIDCClientConfig(authnConfig, api.TargetNamespace, api.OpenShiftConsoleName)
	if clientConfig == nil {
		c.authStatusHandler.WithCurrentOIDCClient("")
		c.authStatusHandler.Unavailable("OIDCClientConfig", "no OIDC client found")
		return nil
	}

	if len(clientConfig.ClientID) == 0 {
		return fmt.Errorf("no ID set on console's OIDC client")
	}
	c.authStatusHandler.WithCurrentOIDCClient(clientConfig.ClientID)

	if len(clientConfig.ClientSecret.Name) == 0 {
		c.authStatusHandler.Degraded("OIDCClientMissingSecret", "no client secret in the OIDC client config")
		return nil
	}

	clientSecret, err := c.targetNSSecretsLister.Secrets(api.TargetNamespace).Get("console-oauth-config")
	if err != nil {
		c.authStatusHandler.Degraded("OIDCClientSecretGet", err.Error())
		return err
	}

	if caCMName := oidcProvider.Issuer.CertificateAuthority.Name; len(caCMName) > 0 {
		caCM, err := c.configConfigMapLister.ConfigMaps(api.OpenShiftConfigNamespace).Get(caCMName)
		if err != nil {
			return fmt.Errorf("failed to get the CA configMap %q configured for the OIDC provider %q: %w", caCMName, oidcProvider.Name, err)
		}

		// the target may already exist with owner references from a previous
		// single-API deployment on this cluster
		existingTarget, _ := c.targetNSConfigMapLister.ConfigMaps(api.TargetNamespace).Get(caCM.Name)

		_, _, err = resourceapply.SyncPartialConfigMap(ctx,
			c.configMapClient,
			recorder,
			caCM.Namespace, caCM.Name,
			api.TargetNamespace, caCM.Name,
			sets.New[string]("ca-bundle.crt"),
			oidcOwnerRefs(operatorConfig, existingTarget))
		if err != nil {
			return fmt.Errorf("failed to sync the provider's CA configMap: %w", err)
		}
	}

	if valid, msg, err := c.checkClientConfigStatus(authnConfig, clientSecret); err != nil {
		c.authStatusHandler.Degraded("DeploymentOIDCConfig", err.Error())
		return err

	} else if !valid {
		c.authStatusHandler.Progressing("DeploymentOIDCConfig", msg)
		return nil
	}

	c.authStatusHandler.Available("OIDCConfigAvailable", "")
	return nil
}

// checkClientConfigStatus checks whether the current client configuration is being currently in use,
// by looking at the deployment status. It checks whether the deployment is available and updated,
// and also whether the resource versions for the oauth secret and server CA trust configmap match
// the deployment.
func (c *oidcSetupController) checkClientConfigStatus(authnConfig *configv1.Authentication, clientSecret *corev1.Secret) (bool, string, error) {
	depl, err := c.targetNSDeploymentsLister.Deployments(api.OpenShiftConsoleNamespace).Get(api.OpenShiftConsoleDeploymentName)
	if err != nil {
		return false, "", err
	}

	deplAvailableUpdated := deploymentsub.IsAvailableAndUpdated(depl)
	if !deplAvailableUpdated {
		return false, "deployment unavailable or outdated", nil
	}

	if clientSecret.GetResourceVersion() != depl.ObjectMeta.Annotations["console.openshift.io/oauth-secret-version"] {
		return false, "client secret version not up to date in current deployment", nil
	}

	if len(authnConfig.Spec.OIDCProviders) > 0 {
		serverCAConfigName := authnConfig.Spec.OIDCProviders[0].Issuer.CertificateAuthority.Name
		if len(serverCAConfigName) == 0 {
			return deplAvailableUpdated, "", nil
		}

		serverCAConfig, err := c.targetNSConfigMapLister.ConfigMaps(api.OpenShiftConsoleNamespace).Get(serverCAConfigName)
		if err != nil {
			return false, "", err
		}

		if serverCAConfig.GetResourceVersion() != depl.ObjectMeta.Annotations["console.openshift.io/authn-ca-trust-config-version"] {
			return false, "OIDC provider CA version not up to date in current deployment", nil
		}
	}

	return deplAvailableUpdated, "", nil
}

// handleStatus returns whether sync should happen and any error encountering
// determining the operator's management state
// TODO: extract this logic to where it can be used for all controllers
func (c *oidcSetupController) handleManaged() (bool, error) {
	operatorSpec, _, _, err := c.operatorClient.GetOperatorState()
	if err != nil {
		return false, fmt.Errorf("failed to retrieve operator config: %w", err)
	}

	switch managementState := operatorSpec.ManagementState; managementState {
	case operatorv1.Managed:
		klog.V(4).Infoln("console is in a managed state.")
		return true, nil
	case operatorv1.Unmanaged:
		klog.V(4).Infoln("console is in an unmanaged state.")
		return false, nil
	case operatorv1.Removed:
		klog.V(4).Infoln("console has been removed.")
		return false, nil
	default:
		return false, fmt.Errorf("console is in an unknown state: %v", managementState)
	}
}
