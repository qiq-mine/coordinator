package artifact

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/qiq-mine/coordinator/internal/inventory"
)

func TestResolve_ReadsMetaWithoutDownloading(t *testing.T) {
	const wantSHA = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	var gotBodyGET atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/portal/v1.2.3.tar.gz" && r.Method == http.MethodHead:
			w.Header().Set("Content-Length", "4096")
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == "/portal/v1.2.3.tar.gz" && r.Method == http.MethodGet:
			gotBodyGET.Store(true)
			w.WriteHeader(http.StatusInternalServerError)
		case r.URL.Path == "/portal/v1.2.3.tar.gz.sha256" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(wantSHA + "  v1.2.3.tar.gz\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	proj := inventory.Project{
		Name: "portal",
		Build: inventory.BuildSpec{
			Where:    "ci",
			Artifact: srv.URL + "/portal/{{version}}.tar.gz",
		},
	}

	meta, err := Resolve(context.Background(), proj, "v1.2.3", srv.Client())
	if err != nil {
		t.Fatalf("Resolve failed: %v", err)
	}
	if gotBodyGET.Load() {
		t.Fatal("Resolve must never send GET for artifact body")
	}
	if meta.SHA256 != wantSHA || meta.Size != 4096 || meta.Source != "ci" {
		t.Fatalf("unexpected meta: %+v", meta)
	}
}

func TestResolveWithStore_SendsCredentialOnlyToConfiguredHost(t *testing.T) {
	const wantSHA = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	const token = "store-secret-token"

	var storeAuth, otherAuth atomic.Value
	storeAuth.Store("")
	otherAuth.Store("")

	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		storeAuth.Store(r.Header.Get("Authorization"))
		switch {
		case r.URL.Path == "/portal/v1.2.3.tar.gz" && r.Method == http.MethodHead:
			w.Header().Set("Content-Length", "4096")
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == "/portal/v1.2.3.tar.gz.sha256" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(wantSHA + "  v1.2.3.tar.gz\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer store.Close()

	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		otherAuth.Store(r.Header.Get("Authorization"))
		switch {
		case r.URL.Path == "/portal/v1.2.3.tar.gz" && r.Method == http.MethodHead:
			w.Header().Set("Content-Length", "4096")
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == "/portal/v1.2.3.tar.gz.sha256" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(wantSHA + "  v1.2.3.tar.gz\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer other.Close()

	auth := StoreAuth{StoreURL: store.URL, Credential: token}

	projStore := inventory.Project{
		Name:  "portal",
		Build: inventory.BuildSpec{Where: "ci", Artifact: store.URL + "/portal/{{version}}.tar.gz"},
	}
	if _, err := ResolveWithStore(context.Background(), projStore, "v1.2.3", store.Client(), auth); err != nil {
		t.Fatalf("store resolve: %v", err)
	}
	if got := storeAuth.Load().(string); got != "Bearer "+token {
		t.Fatalf("store Authorization = %q, want Bearer token", got)
	}

	projOther := inventory.Project{
		Name:  "portal",
		Build: inventory.BuildSpec{Where: "ci", Artifact: other.URL + "/portal/{{version}}.tar.gz"},
	}
	if _, err := ResolveWithStore(context.Background(), projOther, "v1.2.3", other.Client(), auth); err != nil {
		t.Fatalf("other host resolve: %v", err)
	}
	if got := otherAuth.Load().(string); got != "" {
		t.Fatalf("credential leaked to other host: Authorization=%q", got)
	}
}

func TestResolveWithStore_DoesNotForwardCredentialOnCrossHostRedirect(t *testing.T) {
	const wantSHA = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	const token = "store-secret-token"

	var redirectedAuth atomic.Value
	redirectedAuth.Store("unset")

	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirectedAuth.Store(r.Header.Get("Authorization"))
		switch {
		case strings.HasSuffix(r.URL.Path, ".tar.gz") && r.Method == http.MethodHead:
			w.Header().Set("Content-Length", "2048")
			w.WriteHeader(http.StatusOK)
		case strings.HasSuffix(r.URL.Path, ".sha256") && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(wantSHA + "\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer other.Close()

	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusFound)
	}))
	defer store.Close()

	proj := inventory.Project{
		Name:  "portal",
		Build: inventory.BuildSpec{Where: "ci", Artifact: store.URL + "/portal/{{version}}.tar.gz"},
	}
	meta, err := ResolveWithStore(context.Background(), proj, "v1.2.3", store.Client(), StoreAuth{
		StoreURL:   store.URL,
		Credential: token,
	})
	if err != nil {
		t.Fatalf("resolve after redirect: %v", err)
	}
	if meta.SHA256 != wantSHA {
		t.Fatalf("sha = %s", meta.SHA256)
	}
	if got := redirectedAuth.Load().(string); got != "" {
		t.Fatalf("cross-host redirect forwarded credential: %q", got)
	}
}

func TestResolveWithStore_DoesNotSendCredentialWhenHTTPSStoreDowngradesToHTTP(t *testing.T) {
	const wantSHA = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	const token = "store-secret-token"
	var gotAuth atomic.Value
	gotAuth.Store("")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth.Store(r.Header.Get("Authorization"))
		switch {
		case r.URL.Path == "/portal/v1.2.3.tar.gz" && r.Method == http.MethodHead:
			w.Header().Set("Content-Length", "4096")
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == "/portal/v1.2.3.tar.gz.sha256" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(wantSHA + "\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	proj := inventory.Project{
		Name:  "portal",
		Build: inventory.BuildSpec{Where: "ci", Artifact: srv.URL + "/portal/{{version}}.tar.gz"},
	}
	if _, err := ResolveWithStore(context.Background(), proj, "v1.2.3", srv.Client(), StoreAuth{
		StoreURL:   "https://" + u.Host,
		Credential: token,
	}); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if got := gotAuth.Load().(string); got != "" {
		t.Fatalf("https store credential sent over http: %q", got)
	}
}

func TestSameStoreEndpoint_RequiresMatchingSchemeAndHost(t *testing.T) {
	httpTarget, _ := url.Parse("http://artifacts.example/a.tar.gz")
	httpsTarget, _ := url.Parse("https://artifacts.example/a.tar.gz")
	if sameStoreEndpoint("https://artifacts.example", httpTarget) {
		t.Fatal("https store must not match http target on same host")
	}
	if !sameStoreEndpoint("https://artifacts.example", httpsTarget) {
		t.Fatal("https store should match https target on same host")
	}
	if sameStoreEndpoint("https://artifacts.example", mustParseURL("https://other.example/a")) {
		t.Fatal("different host must not match")
	}
}

func mustParseURL(raw string) *url.URL {
	u, err := url.Parse(raw)
	if err != nil {
		panic(err)
	}
	return u
}

func TestValidateMeta(t *testing.T) {
	const okSHA = "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"
	cases := []struct {
		name    string
		meta    Meta
		wantErr bool
	}{
		{"valid https", Meta{URL: "https://artifacts.internal/a.tar.gz", SHA256: okSHA, Size: 100}, false},
		{"file scheme rejected", Meta{URL: "file:///etc/passwd", SHA256: okSHA, Size: 100}, true},
		{"newline in url rejected", Meta{URL: "https://a.internal/x\nfoo", SHA256: okSHA, Size: 100}, true},
		{"bad sha256 length", Meta{URL: "https://a.internal/x", SHA256: "deadbeef", Size: 100}, true},
		{"bad sha256 chars", Meta{URL: "https://a.internal/x", SHA256: strings.Repeat("z", 64), Size: 100}, true},
		{"zero size rejected", Meta{URL: "https://a.internal/x", SHA256: okSHA, Size: 0}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateMeta(tc.meta)
			if (err != nil) != tc.wantErr {
				t.Errorf("ValidateMeta(%+v) err = %v, wantErr=%v", tc.meta, err, tc.wantErr)
			}
		})
	}
}
