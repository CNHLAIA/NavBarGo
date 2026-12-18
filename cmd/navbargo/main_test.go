package main

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestServeStartStopAndBackupLifecycle(t *testing.T) {
	dataDir := t.TempDir()
	webDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(webDir, "index.html"), []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}

	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := probe.Addr().String()
	_ = probe.Close()

	t.Setenv("NAVBARGO_DATA_DIR", dataDir)
	t.Setenv("NAVBARGO_WEB_DIR", webDir)
	t.Setenv("NAVBARGO_ADDR", addr)
	t.Setenv("NAVBARGO_PUBLIC_URL", "http://"+addr)
	t.Setenv("NAVBARGO_LAN_URL", "")

	// Non-serve command (backup) opens store, runs backup, and exits cleanly without starting serve.
	backupPath := filepath.Join(t.TempDir(), "snap.sqlite")
	if err := runContext(t.Context(), []string{"backup", backupPath}); err != nil {
		t.Fatalf("backup failed: %v", err)
	}
	if _, err := os.Stat(backupPath); err != nil {
		t.Fatalf("backup file missing: %v", err)
	}

	// Serve starts HTTP + icon lifecycle and shuts down cleanly when ctx is canceled.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- runContext(ctx, []string{"serve"})
	}()

	deadline := time.Now().Add(3 * time.Second)
	ready := false
	for time.Now().Before(deadline) {
		resp, err := http.Get("http://" + addr + "/healthz")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusNoContent {
				ready = true
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !ready {
		cancel()
		t.Fatal("serve did not become healthy")
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve returned error on shutdown: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("serve did not exit cleanly after context cancel")
	}
}
