package starter

import (
	// standard lib
	"fmt"
	"reflect"

	// kube
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/client-go/informers"
	corev1listers "k8s.io/client-go/listers/core/v1"
)

// mixedKubeInformersForNamespaces implements
// v1helpers.KubeInformersForNamespaces with each namespace's factory bound
// to the API that owns the namespace: config namespaces to the config
// client, the operand namespace to the deployment client.
//
// It backs the ResourceSyncController in dual-API mode, whose sync rules
// copy ConfigMaps and Secrets from config namespaces into the operand
// namespace: lister reads are served per namespace from the right API,
// while the wrapped deployment client carries the writes (every sync rule's
// destination is the operand namespace). It mirrors the vendored
// v1helpers.kubeInformersForNamespaces, which cannot be constructed with
// factories from two different clients.
type mixedKubeInformersForNamespaces map[string]informers.SharedInformerFactory

var _ interface {
	Start(stopCh <-chan struct{})
	InformersFor(namespace string) informers.SharedInformerFactory
} = mixedKubeInformersForNamespaces{}

func (i mixedKubeInformersForNamespaces) Start(stopCh <-chan struct{}) {
	for _, informer := range i {
		informer.Start(stopCh)
	}
}

func (i mixedKubeInformersForNamespaces) InformersFor(namespace string) informers.SharedInformerFactory {
	return i[namespace]
}

func (i mixedKubeInformersForNamespaces) Namespaces() sets.Set[string] {
	return sets.KeySet(i)
}

func (i mixedKubeInformersForNamespaces) WaitForCacheSync(stopCh <-chan struct{}) map[string]map[reflect.Type]bool {
	ret := map[string]map[reflect.Type]bool{}
	for namespace, informerFactory := range i {
		ret[namespace] = informerFactory.WaitForCacheSync(stopCh)
	}
	return ret
}

func (i mixedKubeInformersForNamespaces) ConfigMapLister() corev1listers.ConfigMapLister {
	return mixedConfigMapLister(i)
}

type mixedConfigMapLister mixedKubeInformersForNamespaces

func (l mixedConfigMapLister) List(selector labels.Selector) (ret []*corev1.ConfigMap, err error) {
	globalInformer, ok := l[""]
	if !ok {
		return nil, fmt.Errorf("combinedLister does not support cross namespace list")
	}

	return globalInformer.Core().V1().ConfigMaps().Lister().List(selector)
}

func (l mixedConfigMapLister) ConfigMaps(namespace string) corev1listers.ConfigMapNamespaceLister {
	informer, ok := l[namespace]
	if !ok {
		// coding error
		panic(fmt.Sprintf("namespace %q is missing", namespace))
	}

	return informer.Core().V1().ConfigMaps().Lister().ConfigMaps(namespace)
}

func (i mixedKubeInformersForNamespaces) SecretLister() corev1listers.SecretLister {
	return mixedSecretLister(i)
}

type mixedSecretLister mixedKubeInformersForNamespaces

func (l mixedSecretLister) List(selector labels.Selector) (ret []*corev1.Secret, err error) {
	globalInformer, ok := l[""]
	if !ok {
		return nil, fmt.Errorf("combinedLister does not support cross namespace list")
	}

	return globalInformer.Core().V1().Secrets().Lister().List(selector)
}

func (l mixedSecretLister) Secrets(namespace string) corev1listers.SecretNamespaceLister {
	informer, ok := l[namespace]
	if !ok {
		// coding error
		panic(fmt.Sprintf("namespace %q is missing", namespace))
	}

	return informer.Core().V1().Secrets().Lister().Secrets(namespace)
}

func (i mixedKubeInformersForNamespaces) PodLister() corev1listers.PodLister {
	return mixedPodLister(i)
}

type mixedPodLister mixedKubeInformersForNamespaces

func (l mixedPodLister) List(selector labels.Selector) (ret []*corev1.Pod, err error) {
	globalInformer, ok := l[""]
	if !ok {
		return nil, fmt.Errorf("combinedLister does not support cross namespace list")
	}

	return globalInformer.Core().V1().Pods().Lister().List(selector)
}

func (l mixedPodLister) Pods(namespace string) corev1listers.PodNamespaceLister {
	informer, ok := l[namespace]
	if !ok {
		// coding error
		panic(fmt.Sprintf("namespace %q is missing", namespace))
	}

	return informer.Core().V1().Pods().Lister().Pods(namespace)
}
