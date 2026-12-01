package serviceaccounts

import (
	"context"
	"testing"
	"time"

	operatorv1 "github.com/openshift/api/operator/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	clocktesting "k8s.io/utils/clock/testing"

	"github.com/openshift/console-operator/pkg/api"
	subresourceutil "github.com/openshift/console-operator/pkg/console/subresource/util"
	"github.com/openshift/library-go/pkg/controller/factory"
	"github.com/openshift/library-go/pkg/operator/events"
)

func newTestServiceAccountController(client *fake.Clientset) *ServiceAccountSyncController {
	return &ServiceAccountSyncController{
		serviceAccountName:   api.OpenShiftConsoleServiceAccountName,
		serviceAccountClient: client.CoreV1(),
	}
}

func testOperatorConfig() *operatorv1.Console {
	return &operatorv1.Console{ObjectMeta: metav1.ObjectMeta{Name: api.ConfigResourceName, UID: "operator-cr-uid"}}
}

// In dual-API mode the service account must be applied without owner
// references, and stale Console owner references on an existing service
// account must be removed rather than dereferenced.
func TestServiceAccountOwnerRefsDualMode(t *testing.T) {
	t.Run("owner refs enabled applies the Console owner ref", func(t *testing.T) {
		subresourceutil.SetOwnerRefsEnabled(true)
		t.Cleanup(func() { subresourceutil.SetOwnerRefsEnabled(true) })

		client := fake.NewSimpleClientset()
		c := newTestServiceAccountController(client)

		sa, err := c.DefaultServiceAccount(testOperatorConfig())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(sa.OwnerReferences) != 1 {
			t.Fatalf("service account has %d owner refs, want 1", len(sa.OwnerReferences))
		}
		if sa.OwnerReferences[0].UID != "operator-cr-uid" {
			t.Errorf("owner ref UID = %q, want %q", sa.OwnerReferences[0].UID, "operator-cr-uid")
		}
	})

	t.Run("owner refs disabled applies without owner refs", func(t *testing.T) {
		subresourceutil.SetOwnerRefsEnabled(false)
		t.Cleanup(func() { subresourceutil.SetOwnerRefsEnabled(true) })

		client := fake.NewSimpleClientset()
		c := newTestServiceAccountController(client)

		sa, err := c.DefaultServiceAccount(testOperatorConfig())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(sa.OwnerReferences) != 0 {
			t.Fatalf("service account has %d owner refs in dual mode, want 0", len(sa.OwnerReferences))
		}
	})

	t.Run("owner refs disabled strips stale owner refs from an existing service account", func(t *testing.T) {
		subresourceutil.SetOwnerRefsEnabled(false)
		t.Cleanup(func() { subresourceutil.SetOwnerRefsEnabled(true) })

		truthy := true
		staleRef := metav1.OwnerReference{
			APIVersion: "operator.openshift.io/v1",
			Kind:       "Console",
			Name:       api.ConfigResourceName,
			UID:        "operator-cr-uid",
			Controller: &truthy,
		}
		existing := &corev1.ServiceAccount{
			ObjectMeta: metav1.ObjectMeta{
				Name:            api.OpenShiftConsoleServiceAccountName,
				Namespace:       api.OpenShiftConsoleNamespace,
				OwnerReferences: []metav1.OwnerReference{staleRef},
			},
		}
		client := fake.NewSimpleClientset(existing)
		c := newTestServiceAccountController(client)

		subresourceutil.SetOwnerRefsEnabled(false)
		recorder := events.NewInMemoryRecorder("test", clocktesting.NewFakePassiveClock(time.Now()))
		syncCtx := factory.NewSyncContext("test", recorder)
		if err := c.SyncServiceAccount(context.Background(), testOperatorConfig(), syncCtx); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		sa, err := client.CoreV1().ServiceAccounts(api.OpenShiftConsoleNamespace).
			Get(context.Background(), api.OpenShiftConsoleServiceAccountName, metav1.GetOptions{})
		if err != nil {
			t.Fatalf("failed to get service account: %v", err)
		}
		if len(sa.OwnerReferences) != 0 {
			t.Errorf("service account kept %d owner refs in dual mode, want them removed", len(sa.OwnerReferences))
		}
	})
}
