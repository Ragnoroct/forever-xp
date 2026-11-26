package main

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBrokerUnixSocketAuthenticationAndRestart(t *testing.T) {
	b := brokerForTest(t, func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/channels/20") {
			t.Error("unexpected mock Discord operation")
		}
		return testDiscordResponse(200, privateTestRoom), nil
	})
	path := filepath.Join(t.TempDir(), "b.sock")
	b.cfg.brokerSocket = path

	start := func() *http.Server {
		t.Helper()
		listener, err := listenBroker(path)
		if err != nil {
			t.Fatal(err)
		}
		server := &http.Server{Handler: b.handler()}
		go server.Serve(listener)
		t.Cleanup(func() { server.Close() })
		return server
	}
	server := start()
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0660 {
		t.Fatalf("broker socket permissions = %v, %v", info, err)
	}
	if other, err := listenBroker(path); err == nil {
		other.Close()
		t.Fatal("broker replaced an active socket")
	}
	ctx := context.Background()
	client := newBrokerClient(b.cfg)
	t.Cleanup(client.http.CloseIdleConnections)
	if err := client.privateChannel(ctx, "20"); err != nil {
		t.Fatalf("valid app credential over Unix socket: %v", err)
	}
	wrong := client
	wrong.key = "different-key"
	if err := wrong.privateChannel(ctx, "20"); err == nil {
		t.Fatal("broker accepted an invalid app credential")
	}
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	stale, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	stale.SetUnlinkOnClose(false)
	if err := stale.Close(); err != nil {
		t.Fatal(err)
	}
	start()
	if err := client.privateChannel(ctx, "20"); err != nil {
		t.Fatalf("app could not reconnect after broker socket replacement: %v", err)
	}
}
