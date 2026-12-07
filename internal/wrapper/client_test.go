package wrapper

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"amdl/internal/config"
)

func TestStatusJSONContractPreservesAPIFields(t *testing.T) {
	t.Parallel()
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeReply(w, 0, "SUCCESS", map[string]any{
			"regions":      []string{"us"},
			"clientCount":  1,
			"ready":        true,
			"keyEpoch":     7,
			"name":         "user@example.com",
			"capabilities": map[string]any{"key": true, "keyFormats": []string{"aes128cbc"}},
			"instances":    []map[string]any{{"id": "acct-1", "region": "us", "name": "user@example.com", "ready": true}},
		})
	}))
	st, err := c.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !st.Ready || !st.LoggedIn || !st.Listed || st.Name != "user@example.com" {
		t.Fatalf("translated status = %#v", st)
	}
	wantInstances := []Instance{{ID: "acct-1", Region: "us", Name: "user@example.com", Ready: true}}
	if !reflect.DeepEqual(st.Instances, wantInstances) {
		t.Fatalf("Instances = %#v, want %#v", st.Instances, wantInstances)
	}
	st.Managed = &Managed{
		Mode:            "serving",
		Accel:           "native",
		Guest:           "runtime-abc",
		Download:        &Download{DoneBytes: 10, TotalBytes: 20},
		NativeAvailable: true,
	}
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"ready", "logged_in", "regions", "login_supported", "managed"} {
		if _, ok := decoded[want]; !ok {
			t.Fatalf("status JSON missing %q: %s", want, raw)
		}
	}
	for _, forbidden := range []string{"instances", "capabilities", "keyEpoch", "name"} {
		if _, ok := decoded[forbidden]; ok {
			t.Fatalf("status JSON leaked internal field %q: %s", forbidden, raw)
		}
	}
	if !strings.Contains(string(raw), `"done_bytes":10`) || !strings.Contains(string(raw), `"total_bytes":20`) {
		t.Fatalf("status JSON missing managed download fields: %s", raw)
	}
}

func TestNewClientConfigMapping(t *testing.T) {
	t.Parallel()
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		writeReply(w, 0, "SUCCESS", map[string]any{"regions": []string{"us"}, "ready": true})
	}))
	t.Cleanup(srv.Close)

	c, err := NewClient(config.WrapperConfig{Address: srv.URL, Token: "secret-key", TimeoutSeconds: 5})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	if _, err := c.Status(context.Background()); err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer secret-key" {
		t.Fatalf("Authorization = %q, want %q", gotAuth, "Bearer secret-key")
	}
	if bad, err := NewClient(config.WrapperConfig{Address: "grpc://127.0.0.1:8080"}); err == nil {
		_ = bad.Close()
		t.Fatal("NewClient() accepted non-HTTP scheme")
	}
}
