//go:build linux && alca_m7

package host

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol/rpc"
)

func TestLinuxPeerIdentity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "peer.sock")
	addr := &net.UnixAddr{Name: path, Net: "unix"}
	ln, err := net.ListenUnix("unix", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	client, err := net.DialUnix("unix", nil, addr)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	server, err := ln.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	gids, err := os.Getgroups()
	if err != nil {
		t.Fatal(err)
	}
	expected := []uint32{uint32(os.Getegid())}
	for _, gid := range gids {
		if gid != os.Getegid() {
			expected = append(expected, uint32(gid))
		}
	}
	for _, conn := range []*net.UnixConn{client, server} {
		peer, err := PeerIdentity(conn)
		if err != nil {
			t.Fatal(err)
		}
		if peer.UID != uint32(os.Geteuid()) || peer.GID != uint32(os.Getegid()) || !slices.Equal(peer.Groups, expected) {
			t.Fatalf("peer=%+v groups=%v", peer, expected)
		}
	}
	client.Close()
	datagram, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: filepath.Join(t.TempDir(), "datagram"), Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer datagram.Close()
	for _, conn := range []*net.UnixConn{client, nil, datagram} {
		if _, err := PeerIdentity(conn); err == nil {
			t.Fatal("accepted invalid connection")
		}
	}
}

func TestLinuxWorkerUID(t *testing.T) {
	uid := uint32(os.Geteuid())
	if uid == 0 {
		t.Skip("requires an unprivileged worker test process")
	}
	for _, allowed := range []uint32{uid, uid + 1} {
		home := t.TempDir()
		addr := &net.UnixAddr{Name: filepath.Join(home, "worker.sock"), Net: "unix"}
		ln, err := net.ListenUnix("unix", addr)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		done := make(chan error, 1)
		self := WorkerIdentity{UserID: "usr_fixture", Name: "alca-test", UID: uid, Home: home}
		go func() {
			done <- ServeWorker(ctx, ln, self, allowed, "/usr/bin/false", filepath.Join(home, "workspace"))
		}()
		conn, err := net.DialUnix("unix", nil, addr)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		conn.SetDeadline(time.Now().Add(2 * time.Second))
		err = WriteFrame(conn, rpc.Request{ID: "1", Method: string(rpc.MethodWorkerStatus), Params: json.RawMessage(`{"user_id":"usr_fixture"}`)})
		var resp rpc.Frame
		if err == nil {
			err = ReadFrame(conn, &resp)
		}
		conn.Close()
		cancel()
		if serveErr := <-done; serveErr != nil {
			t.Fatal(serveErr)
		}
		if allowed != uid {
			if err == nil || os.IsTimeout(err) {
				t.Fatalf("expected rejection: %v", err)
			}
			continue
		}
		var status WorkerStatus
		if err != nil || resp.Kind != rpc.FrameResponse || resp.Response == nil || resp.Response.Error != nil || json.Unmarshal(resp.Response.Result, &status) != nil || status.UserID != "usr_fixture" {
			t.Fatalf("status=%+v err=%v", resp.Response, err)
		}
	}
}
