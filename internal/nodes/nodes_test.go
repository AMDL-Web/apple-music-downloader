package nodes

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"
)

func TestStorePersistenceAndProbing(t *testing.T) {
	t.Parallel()

	amdlNode := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/health":
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case "/api/v1/system":
			_, _ = w.Write([]byte(`{"version":"v2.3.0"}`))
		case "/status":
			_, _ = w.Write([]byte(`{"code":0,"msg":"SUCCESS","data":{"ready":true,"regions":["cn","jp"]}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer amdlNode.Close()

	wrapperOnly := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/status" {
			_, _ = w.Write([]byte(`{"code":0,"msg":"SUCCESS","data":{"ready":true,"regions":["us"]}}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer wrapperOnly.Close()

	path := filepath.Join(t.TempDir(), "nodes.json")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Put(Node{Name: "nas", URL: amdlNode.URL, Label: "Home NAS"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Put(Node{Name: "decrypt", URL: wrapperOnly.URL, Label: "Decrypt Core"}); err != nil {
		t.Fatal(err)
	}

	reloaded, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	got := reloaded.ProbeAll(context.Background(), true)
	if len(got) != 2 {
		t.Fatalf("len(ProbeAll) = %d, want 2", len(got))
	}
	// Sorted by name: decrypt, nas.
	if got[0].Name != "decrypt" || !got[0].Online || !slices.Equal(got[0].Capabilities, []string{CapabilityWrapper}) {
		t.Fatalf("wrapper-only probe = %+v", got[0])
	}
	if got[1].Name != "nas" || !got[1].Online || got[1].Version != "v2.3.0" || !slices.Equal(got[1].Capabilities, []string{CapabilityAMDL, CapabilityWrapper}) {
		t.Fatalf("full amdl probe = %+v", got[1])
	}

	if err := reloaded.Delete("decrypt"); err != nil {
		t.Fatal(err)
	}
	if _, ok := reloaded.Get("decrypt"); ok {
		t.Fatal("deleted node still present")
	}
}
