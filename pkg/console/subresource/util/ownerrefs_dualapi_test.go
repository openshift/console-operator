package util

import (
	"testing"

	operatorv1 "github.com/openshift/api/operator/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/openshift/console-operator/pkg/api"
)

// In dual-API mode operand objects are applied to a cluster that does not
// host the Console CR; owner references must be omitted so the deployment
// cluster's garbage collector does not treat the operands as orphans.
func TestOwnerRefFromDualMode(t *testing.T) {
	cr := &operatorv1.Console{
		ObjectMeta: metav1.ObjectMeta{Name: api.ConfigResourceName, UID: "test-uid"},
	}

	// default (single-cluster) mode is unchanged
	t.Run("enabled", func(t *testing.T) {
		SetOwnerRefsEnabled(true)
		t.Cleanup(func() { SetOwnerRefsEnabled(true) })

		ownerRef := OwnerRefFrom(cr)
		if ownerRef == nil {
			t.Fatal("OwnerRefFrom returned nil with owner refs enabled")
		}
		if ownerRef.UID != "test-uid" || ownerRef.Name != api.ConfigResourceName {
			t.Errorf("unexpected owner ref: %+v", ownerRef)
		}
	})

	t.Run("disabled", func(t *testing.T) {
		SetOwnerRefsEnabled(false)
		t.Cleanup(func() { SetOwnerRefsEnabled(true) })

		if ownerRef := OwnerRefFrom(cr); ownerRef != nil {
			t.Errorf("OwnerRefFrom returned %v with owner refs disabled, want nil", ownerRef)
		}
		// AddOwnerRef must tolerate the nil
		obj := &metav1.ObjectMeta{}
		AddOwnerRef(obj, OwnerRefFrom(cr))
		if len(obj.GetOwnerReferences()) != 0 {
			t.Errorf("AddOwnerRef added references from a nil owner ref: %v", obj.GetOwnerReferences())
		}
	})
}
