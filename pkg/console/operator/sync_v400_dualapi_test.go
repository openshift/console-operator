package operator

import (
	"context"
	"testing"
	"time"

	operatorv1 "github.com/openshift/api/operator/v1"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	corev1listers "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/cache"
	clocktesting "k8s.io/utils/clock/testing"

	"github.com/openshift/console-operator/pkg/api"
	"github.com/openshift/library-go/pkg/operator/events"
)

// newDualModeOperatorClients builds two fake core clientsets standing in for
// the config and deployment APIs, plus a consoleOperator wired to them. The
// config side owns openshift-config-managed writes, the deployment side owns
// operand namespace writes.
func newDualModeOperatorClients(t *testing.T) (configFake, deployFake *fake.Clientset, co *consoleOperator) {
	t.Helper()
	configFake = fake.NewSimpleClientset()
	deployFake = fake.NewSimpleClientset()

	// empty indexer: lister Get returns NotFound, driving the create paths
	cmIndexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{})

	co = &consoleOperator{
		configMapClient:           deployFake.CoreV1(),
		configSideConfigMapClient: configFake.CoreV1(),
		targetNSConfigMapLister:   corev1listers.NewConfigMapLister(cmIndexer),
	}
	return configFake, deployFake, co
}

// SyncConsolePublicConfig writes public-console-config into
// openshift-config-managed, which belongs to the config API.
func TestSyncConsolePublicConfigWritesToConfigSide(t *testing.T) {
	configFake, deployFake, co := newDualModeOperatorClients(t)
	recorder := events.NewInMemoryRecorder("test", clocktesting.NewFakePassiveClock(time.Now()))

	_, _, err := co.SyncConsolePublicConfig(context.Background(), "https://console.example.com", recorder)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	cm, err := configFake.CoreV1().ConfigMaps(api.OpenShiftConfigManagedNamespace).
		Get(context.Background(), api.OpenShiftConsolePublicConfigMapName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("public-console-config missing on the config side: %v", err)
	}
	if got := cm.Data["consoleURL"]; got != "https://console.example.com" {
		t.Errorf("consoleURL = %q, want %q", got, "https://console.example.com")
	}

	// the deployment side must not see it
	_, err = deployFake.CoreV1().ConfigMaps(api.OpenShiftConfigManagedNamespace).
		Get(context.Background(), api.OpenShiftConsolePublicConfigMapName, metav1.GetOptions{})
	if err == nil {
		t.Error("public-console-config leaked to the deployment side")
	}
}

// SyncServiceCAConfigMap writes the service-ca configmap into the operand
// namespace, which belongs to the deployment API.
func TestSyncServiceCAConfigMapWritesToDeploymentSide(t *testing.T) {
	configFake, deployFake, co := newDualModeOperatorClients(t)

	operatorConfig := &operatorv1.Console{ObjectMeta: metav1.ObjectMeta{Name: api.ConfigResourceName, Namespace: ""}}
	_, _, err := co.SyncServiceCAConfigMap(context.Background(), operatorConfig)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	_, err = deployFake.CoreV1().ConfigMaps(api.OpenShiftConsoleNamespace).
		Get(context.Background(), "service-ca", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("service-ca configmap missing on the deployment side: %v", err)
	}

	_, err = configFake.CoreV1().ConfigMaps(api.OpenShiftConsoleNamespace).
		Get(context.Background(), "service-ca", metav1.GetOptions{})
	if err == nil {
		t.Error("service-ca configmap leaked to the config side")
	}
}
