package route

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"testing"

	"github.com/go-test/deep"

	// k8s
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/client-go/tools/cache"

	// openshift
	routev1 "github.com/openshift/api/route/v1"
	routeclientv1 "github.com/openshift/client-go/route/clientset/versioned/typed/route/v1"
	routev1listers "github.com/openshift/client-go/route/listers/route/v1"

	// console-operator
	"github.com/openshift/console-operator/pkg/api"
	routesub "github.com/openshift/console-operator/pkg/console/subresource/route"
)

const (
	validCertificate = `-----BEGIN CERTIFICATE-----
MIICRzCCAfGgAwIBAgIJAIydTIADd+yqMA0GCSqGSIb3DQEBCwUAMH4xCzAJBgNV
BAYTAkdCMQ8wDQYDVQQIDAZMb25kb24xDzANBgNVBAcMBkxvbmRvbjEYMBYGA1UE
CgwPR2xvYmFsIFNlY3VyaXR5MRYwFAYDVQQLDA1JVCBEZXBhcnRtZW50MRswGQYD
VQQDDBJ0ZXN0LWNlcnRpZmljYXRlLTIwIBcNMTcwNDI2MjMyNDU4WhgPMjExNzA0
MDIyMzI0NThaMH4xCzAJBgNVBAYTAkdCMQ8wDQYDVQQIDAZMb25kb24xDzANBgNV
BAcMBkxvbmRvbjEYMBYGA1UECgwPR2xvYmFsIFNlY3VyaXR5MRYwFAYDVQQLDA1J
VCBEZXBhcnRtZW50MRswGQYDVQQDDBJ0ZXN0LWNlcnRpZmljYXRlLTIwXDANBgkq
hkiG9w0BAQEFAANLADBIAkEAuiRet28DV68Dk4A8eqCaqgXmymamUEjW/DxvIQqH
3lbhtm8BwSnS9wUAajSLSWiq3fci2RbRgaSPjUrnbOHCLQIDAQABo1AwTjAdBgNV
HQ4EFgQU0vhI4OPGEOqT+VAWwxdhVvcmgdIwHwYDVR0jBBgwFoAU0vhI4OPGEOqT
+VAWwxdhVvcmgdIwDAYDVR0TBAUwAwEB/zANBgkqhkiG9w0BAQsFAANBALNeJGDe
nV5cXbp9W1bC12Tc8nnNXn4ypLE2JTQAvyp51zoZ8hQoSnRVx/VCY55Yu+br8gQZ
+tW+O/PoE7B3tuY=
-----END CERTIFICATE-----`
	validKey = `-----BEGIN RSA PRIVATE KEY-----
MIIBVgIBADANBgkqhkiG9w0BAQEFAASCAUAwggE8AgEAAkEAuiRet28DV68Dk4A8
eqCaqgXmymamUEjW/DxvIQqH3lbhtm8BwSnS9wUAajSLSWiq3fci2RbRgaSPjUrn
bOHCLQIDAQABAkEArDR1g9IqD3aUImNikDgAngbzqpAokOGyMoxeavzpEaFOgCzi
gi7HF7yHRmZkUt8CzdEvnHSqRjFuaaB0gGA+AQIhAOc8Z1h8ElLRSqaZGgI3jCTp
Izx9HNY//U5NGrXD2+ttAiEAzhOqkqI4+nDab7FpiD7MXI6fO549mEXeVBPvPtsS
OcECIQCIfkpOm+ZBBpO3JXaJynoqK4gGI6ALA/ik6LSUiIlfPQIhAISjd9hlfZME
bDQT1r8Q3Gx+h9LRqQeHgPBQ3F5ylqqBAiBaJ0hkYvrIdWxNlcLqD3065bJpHQ4S
WQkuZUQN1M/Xvg==
-----END RSA PRIVATE KEY-----`
	invalidCertificate = `
-----BEGIN CERTIFICATE-----
MIIEBDCCAuygAwIBAgIDAjppMA0GCSqGSIb3DQEBBQUAMEIxCzAJBgNVBAYTAlVT
WHPbqCRiOwY1nQ2pM714A5AuTHhdUDqB1O6gyHA43LL5Z/qHQF1hwFGPa4NrzQU6
yuGnBXj8ytqU0CwIPX4WecigUCAkVDNx
-----END CERTIFICATE-----`
	invalidKey = `
-----BEGIN RSA PRIVATE KEY-----
MIIJKQIBAAKCAgEAw2jtDhf4X2W8182vtAiwXUk/Zr7mruiiFt3y4l7YRBXaazmI
eIWaEkvN9O90gL09Cx5jgq6mP1pjCzHsEFhnICziFd1r+M3cMeb4EAqwMZ84
-----END RSA PRIVATE KEY-----`
)

type certificateData struct {
	keyPEM         []byte
	certificatePEM []byte
	certificate    *tls.Certificate
}

func newCertificateData(certificatePEM string, keyPEM string) *certificateData {
	certificate, err := tls.X509KeyPair([]byte(certificatePEM), []byte(keyPEM))
	if err != nil {
		panic(fmt.Sprintf("Unable to initialize certificate: %v", err))
	}
	certs, err := x509.ParseCertificates(certificate.Certificate[0])
	if err != nil {
		panic(fmt.Sprintf("Unable to initialize certificate leaf: %v", err))
	}
	certificate.Leaf = certs[0]
	return &certificateData{
		keyPEM:         []byte(keyPEM),
		certificatePEM: []byte(certificatePEM),
		certificate:    &certificate,
	}
}

func TestValidateCustomCertSecret(t *testing.T) {
	type args struct {
		secret *corev1.Secret
	}
	type want struct {
		customTLSCert *routesub.CustomTLSCert
		err           error
	}
	tests := []struct {
		name string
		args args
		want want
	}{
		{
			name: "Test valid custom cert secret",
			args: args{
				secret: &corev1.Secret{
					Type: corev1.SecretTypeTLS,
					Data: map[string][]byte{
						corev1.TLSCertKey:       []byte(validCertificate),
						corev1.TLSPrivateKeyKey: []byte(validKey),
					},
				},
			},
			want: want{
				customTLSCert: &routesub.CustomTLSCert{
					Certificate: validCertificate,
					Key:         validKey,
				},
				err: nil,
			},
		},
		{
			name: "Test custom cert secret with invalid type",
			args: args{
				secret: &corev1.Secret{
					Type: corev1.SecretTypeSSHAuth,
					Data: map[string][]byte{
						corev1.TLSCertKey:       []byte(validCertificate),
						corev1.TLSPrivateKeyKey: []byte(validKey),
					},
				},
			},
			want: want{
				customTLSCert: nil,
				err:           fmt.Errorf("custom cert secret is not in %q type, instead uses %q type", corev1.SecretTypeTLS, corev1.SecretTypeSSHAuth),
			},
		},
		{
			name: "Test custom cert secret missing 'tls.key' data field",
			args: args{
				secret: &corev1.Secret{
					Type: corev1.SecretTypeTLS,
					Data: map[string][]byte{
						corev1.TLSCertKey: []byte(validCertificate),
					},
				},
			},
			want: want{
				customTLSCert: nil,
				err:           fmt.Errorf("custom cert secret data doesn't contain '%s' entry", corev1.TLSPrivateKeyKey),
			},
		},
		{
			name: "Test custom cert secret missing 'tls.crt' data field",
			args: args{
				secret: &corev1.Secret{
					Type: corev1.SecretTypeTLS,
					Data: map[string][]byte{
						corev1.TLSPrivateKeyKey: []byte(validKey),
					},
				},
			},
			want: want{
				customTLSCert: nil,
				err:           fmt.Errorf("custom cert secret data doesn't contain '%s' entry", corev1.TLSCertKey),
			},
		},
		{
			name: "Test custom cert secret with invalid TLS cert",
			args: args{
				secret: &corev1.Secret{
					Type: corev1.SecretTypeTLS,
					Data: map[string][]byte{
						corev1.TLSCertKey:       []byte(invalidCertificate),
						corev1.TLSPrivateKeyKey: []byte(validKey),
					},
				},
			},
			want: want{
				customTLSCert: nil,
				err:           fmt.Errorf("failed to verify custom certificate PEM: %w", fmt.Errorf("x509: malformed certificate")),
			},
		},
		{
			name: "Test custom cert secret with invalid TLS key",
			args: args{
				secret: &corev1.Secret{
					Type: corev1.SecretTypeTLS,
					Data: map[string][]byte{
						corev1.TLSCertKey:       []byte(validCertificate),
						corev1.TLSPrivateKeyKey: []byte(invalidKey),
					},
				},
			},
			want: want{
				customTLSCert: nil,
				err:           fmt.Errorf("failed to verify custom key PEM: %w", fmt.Errorf("block RSA PRIVATE KEY is not valid key PEM")),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			customTLSCert, err := ValidateCustomCertSecret(tt.args.secret)
			if diff := deep.Equal(customTLSCert, tt.want.customTLSCert); diff != nil {
				t.Error(diff)
			}
			if diff := deep.Equal(err, tt.want.err); diff != nil {
				t.Error(diff)
			}
		})
	}
}

// fakeRoutesGetter records the namespace passed to Routes and returns a
// RouteInterface whose Delete result is fixed by the test.
type fakeRoutesGetter struct {
	route routeclientv1.RouteInterface
	ns    string
}

func (f *fakeRoutesGetter) Routes(namespace string) routeclientv1.RouteInterface {
	f.ns = namespace
	return f.route
}

// fakeRouteDeleter implements the Delete call used by route cleanup.
// Other RouteInterface methods are unused and panic if invoked.
// deleteErrs, when set, overrides deleteErr for named routes.
type fakeRouteDeleter struct {
	routeclientv1.RouteInterface
	deleteErr  error
	deleteErrs map[string]error
	deleted    []string
}

func (f *fakeRouteDeleter) Delete(_ context.Context, name string, _ metav1.DeleteOptions) error {
	f.deleted = append(f.deleted, name)
	if f.deleteErrs != nil {
		if err, ok := f.deleteErrs[name]; ok {
			return err
		}
	}
	return f.deleteErr
}

func TestRemoveRoute(t *testing.T) {
	const routeName = "console"
	routeGR := schema.GroupResource{Group: routev1.GroupName, Resource: "routes"}

	tests := []struct {
		name      string
		deleteErr error
		wantErr   error
	}{
		{
			name:      "delete succeeds when route exists",
			deleteErr: nil,
			wantErr:   nil,
		},
		{
			name:      "returns nil when route is not found",
			deleteErr: apierrors.NewNotFound(routeGR, routeName),
			wantErr:   nil,
		},
		{
			name:      "returns nil on server timeout",
			deleteErr: apierrors.NewServerTimeout(routeGR, "delete", 1),
			wantErr:   nil,
		},
		{
			name:      "returns nil on service unavailable",
			deleteErr: apierrors.NewServiceUnavailable("apiserver temporarily unavailable"),
			wantErr:   nil,
		},
		{
			name:      "returns nil on too many requests",
			deleteErr: apierrors.NewTooManyRequests("apiserver is throttling", 1),
			wantErr:   nil,
		},
		{
			name:      "returns nil on timeout",
			deleteErr: apierrors.NewTimeoutError("request timed out", 1),
			wantErr:   nil,
		},
		{
			name:      "returns the error on a real failure",
			deleteErr: apierrors.NewForbidden(routeGR, routeName, fmt.Errorf("denied")),
			wantErr:   apierrors.NewForbidden(routeGR, routeName, fmt.Errorf("denied")),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			deleter := &fakeRouteDeleter{deleteErr: tt.deleteErr}
			getter := &fakeRoutesGetter{route: deleter}
			c := &RouteSyncController{routeClient: getter}

			err := c.removeRoute(context.Background(), routeName)
			if diff := deep.Equal(err, tt.wantErr); diff != nil {
				t.Error(diff)
			}
			if getter.ns != api.OpenShiftConsoleNamespace {
				t.Errorf("Routes() namespace = %q, want %q", getter.ns, api.OpenShiftConsoleNamespace)
			}
			if diff := deep.Equal(deleter.deleted, []string{routeName}); diff != nil {
				t.Errorf("deleted routes: %v", diff)
			}
		})
	}
}

func newAdditionalRoute(name string) *routev1.Route {
	return &routev1.Route{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: api.OpenShiftConsoleNamespace,
			Labels: map[string]string{
				routesub.AdditionalRouteLabel: "true",
			},
		},
	}
}

func newRouteLister(t *testing.T, routes ...*routev1.Route) routev1listers.RouteLister {
	t.Helper()
	indexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	for _, route := range routes {
		if err := indexer.Add(route); err != nil {
			t.Fatalf("add route %s: %v", route.Name, err)
		}
	}
	return routev1listers.NewRouteLister(indexer)
}

func TestCleanupOrphanedAdditionalRoutes(t *testing.T) {
	const (
		controllerRoute = "console"
		orphan          = "console-orphan"
	)
	routeGR := schema.GroupResource{Group: routev1.GroupName, Resource: "routes"}
	forbidden := apierrors.NewForbidden(routeGR, orphan, fmt.Errorf("denied"))

	tests := []struct {
		name        string
		routes      []*routev1.Route
		desired     []string
		deleteErr   error
		deleteErrs  map[string]error
		wantErr     error
		wantDeleted []string
	}{
		{
			name:        "delete succeeds when orphaned route exists",
			routes:      []*routev1.Route{newAdditionalRoute(orphan)},
			wantDeleted: []string{orphan},
		},
		{
			name:        "returns nil when route is not found",
			routes:      []*routev1.Route{newAdditionalRoute(orphan)},
			deleteErr:   apierrors.NewNotFound(routeGR, orphan),
			wantDeleted: []string{orphan},
		},
		{
			name:        "returns nil on server timeout",
			routes:      []*routev1.Route{newAdditionalRoute(orphan)},
			deleteErr:   apierrors.NewServerTimeout(routeGR, "delete", 1),
			wantDeleted: []string{orphan},
		},
		{
			name:        "returns nil on service unavailable",
			routes:      []*routev1.Route{newAdditionalRoute(orphan)},
			deleteErr:   apierrors.NewServiceUnavailable("apiserver temporarily unavailable"),
			wantDeleted: []string{orphan},
		},
		{
			name:        "returns nil on too many requests",
			routes:      []*routev1.Route{newAdditionalRoute(orphan)},
			deleteErr:   apierrors.NewTooManyRequests("apiserver is throttling", 1),
			wantDeleted: []string{orphan},
		},
		{
			name:        "returns nil on timeout",
			routes:      []*routev1.Route{newAdditionalRoute(orphan)},
			deleteErr:   apierrors.NewTimeoutError("request timed out", 1),
			wantDeleted: []string{orphan},
		},
		{
			name:        "returns the error on a real failure",
			routes:      []*routev1.Route{newAdditionalRoute(orphan)},
			deleteErr:   forbidden,
			wantErr:     forbidden,
			wantDeleted: []string{orphan},
		},
		{
			name:   "transient error does not stop cleanup of later orphans",
			routes: []*routev1.Route{newAdditionalRoute("console-a"), newAdditionalRoute("console-b")},
			deleteErrs: map[string]error{
				"console-a": apierrors.NewServerTimeout(routeGR, "delete", 1),
			},
			wantDeleted: []string{"console-a", "console-b"},
		},
		{
			name: "skips desired routes and routes owned by another controller",
			routes: []*routev1.Route{
				newAdditionalRoute("console-kept"),
				newAdditionalRoute(orphan),
				newAdditionalRoute("downloads-orphan"),
			},
			desired:     []string{"console-kept"},
			wantDeleted: []string{orphan},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			deleter := &fakeRouteDeleter{deleteErr: tt.deleteErr, deleteErrs: tt.deleteErrs}
			getter := &fakeRoutesGetter{route: deleter}
			c := &RouteSyncController{
				routeName:   controllerRoute,
				routeClient: getter,
				routeLister: newRouteLister(t, tt.routes...),
			}

			err := c.cleanupOrphanedAdditionalRoutes(context.Background(), sets.NewString(tt.desired...))
			if tt.wantErr == nil {
				if err != nil {
					t.Fatalf("cleanupOrphanedAdditionalRoutes() = %v, want nil", err)
				}
			} else if !errors.Is(err, tt.wantErr) {
				t.Fatalf("cleanupOrphanedAdditionalRoutes() = %v, want %v", err, tt.wantErr)
			}
			if getter.ns != api.OpenShiftConsoleNamespace && len(tt.wantDeleted) > 0 {
				t.Errorf("Routes() namespace = %q, want %q", getter.ns, api.OpenShiftConsoleNamespace)
			}
			if diff := deep.Equal(sets.NewString(deleter.deleted...).List(), sets.NewString(tt.wantDeleted...).List()); diff != nil {
				t.Errorf("deleted routes: %v", diff)
			}
		})
	}
}
