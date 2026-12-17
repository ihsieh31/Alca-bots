//go:build linux && alca_m7

package control_test

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/edge/control"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

func TestLinuxControlPeer(t *testing.T) {
	groups, err := os.Getgroups()
	if err != nil {
		t.Fatal(err)
	}
	denied := 1
	for denied == os.Getegid() || slices.Contains(groups, denied) {
		denied++
	}
	for _, gid := range []int{os.Getegid(), denied, 0} {
		path := filepath.Join(t.TempDir(), "control.sock")
		ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		srv := control.New(nil, nil, &fakeHealth{health: protocol.Health{State: "ok"}}, uint32(gid))
		done := make(chan error, 1)
		go func() { done <- srv.Serve(ctx, ln) }()
		raw, callErr := control.Call(ctx, path, "health", nil)
		cancel()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if os.Geteuid() == 0 || gid == 0 || gid == denied {
			if callErr == nil {
				t.Fatalf("unexpectedly accepted gid %d", gid)
			}
			continue
		}
		var health protocol.Health
		if callErr != nil || json.Unmarshal(raw, &health) != nil || health.State != "ok" {
			t.Fatalf("health=%s err=%v", raw, callErr)
		}
	}
}
