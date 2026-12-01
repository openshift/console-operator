package starter

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/client-go/kubernetes/fake"
	clocktesting "k8s.io/utils/clock/testing"

	// openshift
	"github.com/openshift/console-operator/pkg/api"
	"github.com/openshift/library-go/pkg/operator/events"
	"github.com/openshift/library-go/pkg/operator/resource/resourceapply"
)

func TestRoutingConfigMapsGetterRoutesByNamespace(t *testing.T) {
	configFake := fake.NewSimpleClientset()
	deployFake := fake.NewSimpleClientset()

	getter := routingConfigMapsGetter{config: configFake.CoreV1(), deploy: deployFake.CoreV1()}

	// a write to a config namespace must land on the config client
	_, err := getter.ConfigMaps(api.OpenShiftConfigNamespace).Create(context.Background(),
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "in-config", Namespace: api.OpenShiftConfigNamespace}},
		metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, err := configFake.CoreV1().ConfigMaps(api.OpenShiftConfigNamespace).Get(context.Background(), "in-config", metav1.GetOptions{}); err != nil {
		t.Errorf("configmap not on the config client: %v", err)
	}
	if _, err := deployFake.CoreV1().ConfigMaps(api.OpenShiftConfigNamespace).Get(context.Background(), "in-config", metav1.GetOptions{}); err == nil {
		t.Error("configmap leaked to the deployment client")
	}

	// a write to any other namespace (the operand one) must land on the deployment client
	_, err = getter.ConfigMaps(api.OpenShiftConsoleNamespace).Create(context.Background(),
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "in-operand", Namespace: api.OpenShiftConsoleNamespace}},
		metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, err := deployFake.CoreV1().ConfigMaps(api.OpenShiftConsoleNamespace).Get(context.Background(), "in-operand", metav1.GetOptions{}); err != nil {
		t.Errorf("configmap not on the deployment client: %v", err)
	}
	if _, err := configFake.CoreV1().ConfigMaps(api.OpenShiftConsoleNamespace).Get(context.Background(), "in-operand", metav1.GetOptions{}); err == nil {
		t.Error("configmap leaked to the config client")
	}
}

// The oidcsetup CA copy must survive the source existing only on the config
// cluster: SyncPartialConfigMap does a live Get on the source namespace, and
// a deployment-side client would see NotFound there and delete the operand's
// CA ConfigMap on every sync.
func TestSyncPartialConfigMapViaRoutingGetterCopiesAcrossAPIs(t *testing.T) {
	const caName = "oidc-ca"
	sourceCM := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: caName, Namespace: api.OpenShiftConfigNamespace},
		Data:       map[string]string{"ca-bundle.crt": "-----BEGIN CERTIFICATE-----"},
	}
	// the source exists ONLY on the config side
	configFake := fake.NewSimpleClientset(sourceCM)
	deployFake := fake.NewSimpleClientset()

	getter := routingConfigMapsGetter{config: configFake.CoreV1(), deploy: deployFake.CoreV1()}
	recorder := events.NewInMemoryRecorder("test", clocktesting.NewFakePassiveClock(time.Now()))

	_, _, err := resourceapply.SyncPartialConfigMap(
		context.Background(),
		getter,
		recorder,
		api.OpenShiftConfigNamespace, caName,
		api.OpenShiftConsoleNamespace, caName,
		sets.New[string]("ca-bundle.crt"),
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	copied, err := deployFake.CoreV1().ConfigMaps(api.OpenShiftConsoleNamespace).Get(context.Background(), caName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("CA configmap missing on the deployment side: %v", err)
	}
	if got := copied.Data["ca-bundle.crt"]; got != "-----BEGIN CERTIFICATE-----" {
		t.Errorf("ca-bundle.crt = %q, want the source value", got)
	}

	// regression guard for the deletion hazard: the source is absent from
	// the deployment cluster's openshift-config, yet the target must survive
	_, err = deployFake.CoreV1().ConfigMaps(api.OpenShiftConsoleNamespace).Get(context.Background(), caName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		t.Fatal("target CA configmap was deleted because the source lookup was routed to the wrong side")
	}

	// and the copy must not land back on the config side's operand namespace
	_, err = configFake.CoreV1().ConfigMaps(api.OpenShiftConsoleNamespace).Get(context.Background(), caName, metav1.GetOptions{})
	if err == nil {
		t.Error("target CA configmap leaked to the config side")
	}
}
