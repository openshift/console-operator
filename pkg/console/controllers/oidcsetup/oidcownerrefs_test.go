package oidcsetup

import (
	"testing"

	operatorv1 "github.com/openshift/api/operator/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/openshift/console-operator/pkg/api"
	subresourceutil "github.com/openshift/console-operator/pkg/console/subresource/util"
)

func TestOidcOwnerRefs(t *testing.T) {
	operatorConfig := &operatorv1.Console{ObjectMeta: metav1.ObjectMeta{Name: api.ConfigResourceName, UID: "cr-uid"}}
	existingTarget := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "oidc-ca",
			Namespace:       api.OpenShiftConsoleNamespace,
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "operator.openshift.io/v1", Kind: "Console", Name: api.ConfigResourceName, UID: "old-cr-uid"}},
		},
	}

	t.Run("single mode keeps the Console owner reference", func(t *testing.T) {
		subresourceutil.SetOwnerRefsEnabled(true)
		t.Cleanup(func() { subresourceutil.SetOwnerRefsEnabled(true) })

		refs := oidcOwnerRefs(operatorConfig, existingTarget)
		if len(refs) != 1 || refs[0].UID != "cr-uid" {
			t.Errorf("refs = %+v, want the single Console owner reference", refs)
		}
	})

	t.Run("dual mode marks existing target references for removal", func(t *testing.T) {
		subresourceutil.SetOwnerRefsEnabled(false)
		t.Cleanup(func() { subresourceutil.SetOwnerRefsEnabled(true) })

		refs := oidcOwnerRefs(operatorConfig, existingTarget)
		if len(refs) != 1 {
			t.Fatalf("refs = %+v, want one removal marker", refs)
		}
		if refs[0].UID != "old-cr-uid-" {
			t.Errorf("removal marker UID = %q, want %q", refs[0].UID, "old-cr-uid-")
		}
	})

	t.Run("dual mode with no existing target has no references", func(t *testing.T) {
		subresourceutil.SetOwnerRefsEnabled(false)
		t.Cleanup(func() { subresourceutil.SetOwnerRefsEnabled(true) })

		if refs := oidcOwnerRefs(operatorConfig, nil); len(refs) != 0 {
			t.Errorf("refs = %+v, want none", refs)
		}
	})
}
