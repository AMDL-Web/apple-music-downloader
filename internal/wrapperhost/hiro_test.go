package wrapperhost

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"amdl/internal/config"
	"amdl/internal/wrapper"
)

func TestHiroSupervisorLifecycle(t *testing.T) {
	dir := t.TempDir()
	h := Home{Dir: dir}

	t0 := time.Now()
	in, err := h.InstallHiro(t0)
	installDur := time.Since(t0)
	if err != nil {
		t.Fatalf("InstallHiro: %v", err)
	}
	if !in.Hiro() || !in.Native() || in.NeedsUpdate() || in.Port == 0 {
		t.Fatalf("Installed = %+v", in)
	}

	sup, err := NewSupervisor(h, "", NativeAccel, nil)
	if err != nil {
		t.Fatalf("NewSupervisor: %v", err)
	}

	readyCh := make(chan struct{}, 1)
	sup.stateChanged = func() {
		if sup.st.Mode == "serving" {
			select {
			case readyCh <- struct{}{}:
			default:
			}
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	bootStart := time.Now()
	go func() {
		defer close(done)
		sup.Run(ctx)
	}()

	select {
	case <-readyCh:
	case <-time.After(5 * time.Second):
		cancel()
		<-done
		t.Fatal("timed out waiting for hiro supervisor to serve")
	}
	bootDur := time.Since(bootStart)
	t.Logf("amdl hiro install=%v boot=%v url=%s", installDur, bootDur, sup.URL())

	m := sup.Managed()
	if m.Mode != "serving" || m.Accel != NativeAccel || m.QEMU != "" || m.NativeAvailable {
		t.Fatalf("Managed = %+v", m)
	}

	// Verify /status advertises compact aes128cbc capabilities and wrapper.Client parses it.
	resp, err := http.Get(sup.URL() + "/status")
	if err != nil {
		t.Fatalf("GET /status: %v", err)
	}
	var env struct {
		Code int `json:"code"`
		Data struct {
			Ready        bool `json:"ready"`
			Capabilities struct {
				Key        bool     `json:"key"`
				KeyFormats []string `json:"keyFormats"`
			} `json:"capabilities"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
		resp.Body.Close()
		t.Fatalf("decode /status: %v", err)
	}
	resp.Body.Close()
	if env.Code != 0 || !env.Data.Ready || !env.Data.Capabilities.Key || len(env.Data.Capabilities.KeyFormats) == 0 || env.Data.Capabilities.KeyFormats[0] != "aes128cbc" {
		t.Fatalf("unexpected /status payload: %+v", env)
	}

	cl, err := wrapper.NewClient(config.WrapperConfig{Address: sup.URL(), TimeoutSeconds: 5})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer cl.Close()
	svc := Service{Wrapper: cl, Sup: sup}
	st, err := svc.Status(context.Background())
	if err != nil {
		t.Fatalf("Service.Status: %v", err)
	}
	if !st.Ready || !st.LoginSupported || st.Managed == nil || st.Managed.Mode != "serving" {
		t.Fatalf("Service.Status = %+v", st)
	}

	// Stop cleanly and verify Uninstall preserves accounts when purge=false and removes on purge=true.
	cancel()
	<-done

	marker := filepath.Join(dir, hiroDir, "instances", "keep-me")
	if err := os.MkdirAll(marker, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := h.Uninstall(false); err != nil {
		t.Fatalf("Uninstall(false): %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("Uninstall(false) removed hiro account dir: %v", err)
	}
	if err := h.Uninstall(true); err != nil {
		t.Fatalf("Uninstall(true): %v", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("Uninstall(true) left hiro account dir behind: %v", err)
	}
}
