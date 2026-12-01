package starter

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openshift/library-go/pkg/controller/controllercmd"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/rest"
)

func TestMain(m *testing.M) {
	// the fake API servers in this package serve the plain list/watch JSON
	// protocol, not the streaming-list protocol the reflector prefers
	os.Setenv("KUBE_FEATURE_WatchListClient", "false")
	os.Exit(m.Run())
}

// listKinds maps the resource segment of a list URL to the list kind the
// informer decoder expects.
var listKinds = map[string]string{
	"configmaps": "ConfigMapList",
	"secrets":    "SecretList",
	"routes":     "RouteList",
}

// fakeAPIServer is a minimal HTTP server standing in for one API server. It
// answers list requests with an empty list of the requested kind and watch
// requests with an empty stream (closing the watch-list initial-events
// window with a bookmark), recording which paths were requested.
type fakeAPIServer struct {
	t         *testing.T
	server    *httptest.Server
	mu        sync.Mutex
	requested map[string]int
}

func newFakeAPIServer(t *testing.T) *fakeAPIServer {
	s := &fakeAPIServer{t: t, requested: map[string]int{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		segments := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		// /api/<version>/namespaces/<ns>/<resource> or
		// /apis/<group>/<version>/namespaces/<ns>/<resource>
		apiVersion := "v1"
		if segments[0] == "apis" {
			apiVersion = segments[1] + "/" + segments[2]
		}
		kind := listKinds[segments[len(segments)-1]]
		if kind == "" {
			s.t.Fatalf("unexpected request path %q", r.URL.Path)
		}

		s.mu.Lock()
		s.requested[r.URL.Path]++
		s.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("watch") == "true" {
			flusher := w.(http.Flusher)
			if r.URL.Query().Get("sendInitialEvents") == "true" {
				// close the initial-events window of the streaming-list
				// (watch-list) protocol so the informer can sync
				fmt.Fprintf(w, `{"type":"BOOKMARK","object":{"kind":%q,"apiVersion":%q,"metadata":{"resourceVersion":"1","annotations":{"k8s.io/initial-events-end":"true"}}}}`+"\n", kind, apiVersion)
				flusher.Flush()
			}
			// keep the watch open until the test ends
			<-r.Context().Done()
			return
		}
		fmt.Fprintf(w, `{"kind":%q,"apiVersion":%q,"metadata":{"resourceVersion":"1"}}`, kind, apiVersion)
	})
	s.server = httptest.NewServer(mux)
	t.Cleanup(s.server.Close)
	return s
}

func (s *fakeAPIServer) host() string {
	return s.server.URL[len("http://"):]
}

func (s *fakeAPIServer) requestCount(path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requested[path]
}

func TestBuildClientsSingleModeAliasesKubeClients(t *testing.T) {
	jsonConfig := &rest.Config{Host: "https://in-cluster.example.com:6443"}
	protoConfig := rest.CopyConfig(jsonConfig)
	controllerContext := &controllercmd.ControllerContext{
		KubeConfig:      jsonConfig,
		ProtoKubeConfig: protoConfig,
	}

	configAPI, err := resolveAPI(controllerContext, "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	deployAPI, err := resolveAPI(controllerContext, "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	cl, err := buildClients(configAPI, deployAPI)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if cl.dualMode {
		t.Error("dualMode is true with both flags unset")
	}
	// the aliasing assertion: one clientset instance serves both names, so
	// the single-cluster path cannot diverge between the two sides
	if cl.configKubeClient != cl.deployKubeClient {
		t.Error("configKubeClient and deployKubeClient are not the same instance in single mode")
	}
}

func TestBuildClientsWiring(t *testing.T) {
	configServer := newFakeAPIServer(t)
	deployServer := newFakeAPIServer(t)

	configKubeconfig := writeKubeconfig(t, "http://"+configServer.host())
	deployKubeconfig := writeKubeconfig(t, "http://"+deployServer.host())

	controllerContext := &controllercmd.ControllerContext{}
	configAPI, err := resolveAPI(controllerContext, configKubeconfig)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	deployAPI, err := resolveAPI(controllerContext, deployKubeconfig)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	cl, err := buildClients(configAPI, deployAPI)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !cl.dualMode {
		t.Error("dualMode is false with both flags set to different kubeconfigs")
	}
	if cl.configKubeClient == cl.deployKubeClient {
		t.Error("configKubeClient and deployKubeClient are the same instance in dual mode")
	}

	// client-to-endpoint wiring; RESTClient construction never contacts the
	// server, so the hosts can be asserted directly
	hostTests := []struct {
		name string
		got  string
		want string
	}{
		{"configKubeClient", cl.configKubeClient.CoreV1().RESTClient().Get().URL().Host, configServer.host()},
		{"deployKubeClient", cl.deployKubeClient.CoreV1().RESTClient().Get().URL().Host, deployServer.host()},
		{"configClient", cl.configClient.ConfigV1().RESTClient().Get().URL().Host, configServer.host()},
		{"operatorConfigClient", cl.operatorConfigClient.OperatorV1().RESTClient().Get().URL().Host, configServer.host()},
		{"consoleClient", cl.consoleClient.ConsoleV1().RESTClient().Get().URL().Host, configServer.host()},
		{"oauthClient", cl.oauthClient.OauthV1().RESTClient().Get().URL().Host, configServer.host()},
		{"apiextensionsClient", cl.apiextensionsClient.ApiextensionsV1().RESTClient().Get().URL().Host, configServer.host()},
		{"routesClient", cl.routesClient.RouteV1().RESTClient().Get().URL().Host, deployServer.host()},
		{"policyClient", cl.policyClient.RESTClient().Get().URL().Host, deployServer.host()},
	}
	for _, tt := range hostTests {
		if tt.got != tt.want {
			t.Errorf("%s wired to %q, want %q", tt.name, tt.got, tt.want)
		}
	}

	// informer-factory-to-client wiring: an informer only lists from the API
	// server its factory's clientset points at, so requesting one informer
	// per factory and waiting for its cache to sync proves the binding. In
	// single mode both names hit the same server and a wrong-client wiring
	// mistake is behaviorally invisible; only this test catches it.
	stopCh := make(chan struct{})
	defer close(stopCh)

	informers := []struct {
		name         string
		start        func()
		hasSynced    func() bool
		wantListPath string
		wantServer   *fakeAPIServer
	}{
		{
			name: "kubeInformersNamespaced",
			start: func() {
				cl.kubeInformersNamespaced.Core().V1().ConfigMaps().Informer()
				cl.kubeInformersNamespaced.Start(stopCh)
			},
			hasSynced: func() bool {
				return cl.kubeInformersNamespaced.Core().V1().ConfigMaps().Informer().HasSynced()
			},
			wantListPath: "/api/v1/namespaces/openshift-console/configmaps",
			wantServer:   deployServer,
		},
		{
			name: "kubeInformersConfigNamespaced",
			start: func() {
				cl.kubeInformersConfigNamespaced.Core().V1().ConfigMaps().Informer()
				cl.kubeInformersConfigNamespaced.Start(stopCh)
			},
			hasSynced: func() bool {
				return cl.kubeInformersConfigNamespaced.Core().V1().ConfigMaps().Informer().HasSynced()
			},
			wantListPath: "/api/v1/namespaces/openshift-config/configmaps",
			wantServer:   configServer,
		},
		{
			name: "kubeInformersManagedNamespaced",
			start: func() {
				cl.kubeInformersManagedNamespaced.Core().V1().ConfigMaps().Informer()
				cl.kubeInformersManagedNamespaced.Start(stopCh)
			},
			hasSynced: func() bool {
				return cl.kubeInformersManagedNamespaced.Core().V1().ConfigMaps().Informer().HasSynced()
			},
			wantListPath: "/api/v1/namespaces/openshift-config-managed/configmaps",
			wantServer:   configServer,
		},
		{
			name: "routesInformersNamespaced",
			start: func() {
				cl.routesInformersNamespaced.Route().V1().Routes().Informer()
				cl.routesInformersNamespaced.Start(stopCh)
			},
			hasSynced: func() bool {
				return cl.routesInformersNamespaced.Route().V1().Routes().Informer().HasSynced()
			},
			wantListPath: "/apis/route.openshift.io/v1/namespaces/openshift-console/routes",
			wantServer:   deployServer,
		},
	}

	for _, inf := range informers {
		t.Run(inf.name, func(t *testing.T) {
			inf.start()
			err := wait.PollUntilContextTimeout(t.Context(), 50*time.Millisecond, 10*time.Second, true,
				func(ctx context.Context) (bool, error) { return inf.hasSynced(), nil })
			if err != nil {
				t.Fatalf("informer failed to sync: %v; config requests: %v; deploy requests: %v", err, configServer.requested, deployServer.requested)
			}
			if got := inf.wantServer.requestCount(inf.wantListPath); got == 0 {
				t.Errorf("factory %s never listed %s from the %s API",
					inf.name, inf.wantListPath, inf.wantServer.host())
			}
		})
	}
}
