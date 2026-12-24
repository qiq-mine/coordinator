package artifact

import (
	"context"
	"net/http"
	"net/http/httptest"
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
