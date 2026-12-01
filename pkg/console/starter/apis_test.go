package starter

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/openshift/library-go/pkg/controller/controllercmd"
	"k8s.io/client-go/rest"
)

// writeKubeconfig writes a minimal kubeconfig pointing at serverURL and
// returns its path.
func writeKubeconfig(t *testing.T, serverURL string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "kubeconfig")
	content := `apiVersion: v1
kind: Config
clusters:
- cluster:
    server: ` + serverURL + `
  name: test-cluster
contexts:
- context:
    cluster: test-cluster
    user: test-user
  name: test-context
current-context: test-context
users:
- name: test-user
  user: {}
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("failed to write kubeconfig: %v", err)
	}
	return path
}

func TestResolveAPIEmptyPathReturnsControllerContextConfigs(t *testing.T) {
	jsonConfig := &rest.Config{Host: "https://in-cluster.example.com:6443"}
	protoConfig := rest.CopyConfig(jsonConfig)
	protoConfig.ContentType = "application/vnd.kubernetes.protobuf"
	controllerContext := &controllercmd.ControllerContext{
		KubeConfig:      jsonConfig,
		ProtoKubeConfig: protoConfig,
	}

	api, err := resolveAPI(controllerContext, "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if api.json != jsonConfig {
		t.Errorf("json config is not the controllerContext.KubeConfig pointer: %v", api.json)
	}
	if api.proto != protoConfig {
		t.Errorf("proto config is not the controllerContext.ProtoKubeConfig pointer: %v", api.proto)
	}
}

func TestResolveAPILoadsKubeconfig(t *testing.T) {
	const serverURL = "https://config-api.example.com:6443"
	kubeconfigPath := writeKubeconfig(t, serverURL)
	controllerContext := &controllercmd.ControllerContext{}

	api, err := resolveAPI(controllerContext, kubeconfigPath)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if api.json == nil {
		t.Fatal("json config is nil")
	}
	if api.json.Host != serverURL {
		t.Errorf("json config host = %q, want %q", api.json.Host, serverURL)
	}
	if api.json.ContentType != "" || api.json.AcceptContentTypes != "" {
		t.Errorf("json config content types not left at JSON defaults: ContentType=%q AcceptContentTypes=%q",
			api.json.ContentType, api.json.AcceptContentTypes)
	}

	// the proto variant must mirror controllercmd's ProtoKubeConfig exactly
	if api.proto == nil {
		t.Fatal("proto config is nil")
	}
	if api.proto == api.json {
		t.Error("proto config must be a copy, not the same pointer as the json config")
	}
	if api.proto.Host != serverURL {
		t.Errorf("proto config host = %q, want %q", api.proto.Host, serverURL)
	}
	if got := api.proto.AcceptContentTypes; got != "application/vnd.kubernetes.protobuf,application/json" {
		t.Errorf("proto AcceptContentTypes = %q, want %q", got, "application/vnd.kubernetes.protobuf,application/json")
	}
	if got := api.proto.ContentType; got != "application/vnd.kubernetes.protobuf" {
		t.Errorf("proto ContentType = %q, want %q", got, "application/vnd.kubernetes.protobuf")
	}

	// mutating the proto copy must not leak into the json config
	api.proto.Host = "https://mutated.example.com"
	if api.json.Host != serverURL {
		t.Errorf("mutating the proto config leaked into the json config: %q", api.json.Host)
	}
}

func TestResolveAPIMissingFileFails(t *testing.T) {
	controllerContext := &controllercmd.ControllerContext{}
	_, err := resolveAPI(controllerContext, "/nonexistent/kubeconfig")
	if err == nil {
		t.Fatal("expected an error for a missing kubeconfig file")
	}
}

func TestResolveAPIsSameKubeconfigFileStaysSingleMode(t *testing.T) {
	kubeconfigPath := writeKubeconfig(t, "https://same-cluster.example.com:6443")
	controllerContext := &controllercmd.ControllerContext{}

	configAPI, deployAPI, err := resolveAPIs(controllerContext, DualAPIOptions{
		ConfigKubeconfig:     kubeconfigPath,
		DeploymentKubeconfig: kubeconfigPath,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// one shared load: the pairs are the same objects, so buildClients keeps
	// single mode and aliases the kube clients
	if configAPI.json != deployAPI.json || configAPI.proto != deployAPI.proto {
		t.Error("both flags naming the same kubeconfig resolved to separate config objects")
	}

	// one flag set, other empty: different configs, dual mode
	configAPI, deployAPI, err = resolveAPIs(controllerContext, DualAPIOptions{
		ConfigKubeconfig: kubeconfigPath,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if configAPI.json == deployAPI.json {
		t.Error("expected different config objects with only one flag set")
	}

	// neither flag set: the controllerContext pointers, unchanged
	jsonConfig := &rest.Config{Host: "https://in-cluster.example.com:6443"}
	protoConfig := rest.CopyConfig(jsonConfig)
	controllerContext = &controllercmd.ControllerContext{KubeConfig: jsonConfig, ProtoKubeConfig: protoConfig}
	configAPI, deployAPI, err = resolveAPIs(controllerContext, DualAPIOptions{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if configAPI.json != jsonConfig || deployAPI.json != jsonConfig || configAPI.proto != protoConfig || deployAPI.proto != protoConfig {
		t.Error("unset flags must pass the controllerContext config pointers to both sides")
	}
}
