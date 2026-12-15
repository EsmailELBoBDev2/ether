package cluster

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestValidateNodeName(t *testing.T) {
	valid := []struct {
		in   string
		want string
	}{
		{"alpha", "alpha"},
		{"  living-room  ", "living-room"},
		{"node_01.west", "node_01.west"},
		{strings.Repeat("a", MaxNodeNameLen), strings.Repeat("a", MaxNodeNameLen)},
	}
	for _, tc := range valid {
		got, err := ValidateNodeName(tc.in)
		if err != nil || got != tc.want {
			t.Fatalf("ValidateNodeName(%q) = (%q, %v), want (%q, nil)", tc.in, got, err, tc.want)
		}
	}

	invalid := []string{
		"",
		"   ",
		"\t\n",
		strings.Repeat("x", MaxNodeNameLen+1),
		"bad\x00name",
		"bad\nname",
		"bad\rname",
		"bad\tname",
		"bad\x1bname",
		"bad\x7fname",
	}
	for _, in := range invalid {
		if got, err := ValidateNodeName(in); err == nil {
			t.Fatalf("ValidateNodeName(%q) = %q, want error", in, got)
		}
	}
}

func TestSaveIdentityNamePreservesNodeID(t *testing.T) {
	t.Setenv(EnvNodeName, "")

	dir := t.TempDir()
	first, err := LoadIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	updated, err := SaveIdentityName(dir, "  studio-node  ")
	if err != nil {
		t.Fatal(err)
	}
	if updated.NodeID != first.NodeID || updated.Name != "studio-node" {
		t.Fatalf("SaveIdentityName = %+v, want NodeID=%q Name=%q", updated, first.NodeID, "studio-node")
	}
	reloaded, err := LoadIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.NodeID != first.NodeID || reloaded.Name != "studio-node" {
		t.Fatalf("reloaded = %+v, want NodeID=%q Name=%q", reloaded, first.NodeID, "studio-node")
	}

	// Invalid names must fail without disturbing node.json.
	if _, err := SaveIdentityName(dir, "   "); err == nil {
		t.Fatal("empty name should fail")
	}
	if _, err := SaveIdentityName(dir, "line\nbreak"); err == nil {
		t.Fatal("control character should fail")
	}
	still, err := LoadIdentity(dir)
	if err != nil || still.NodeID != first.NodeID || still.Name != "studio-node" {
		t.Fatalf("identity changed after invalid save: %+v err=%v", still, err)
	}

	// Missing node.json creates a new NodeID and saves the name.
	freshDir := t.TempDir()
	created, err := SaveIdentityName(freshDir, "edge-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(created.NodeID) != 32 || created.Name != "edge-1" {
		t.Fatalf("fresh SaveIdentityName = %+v", created)
	}

	// Corrupt node.json must not be silently replaced.
	corruptDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(corruptDir, NodeFile), []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := SaveIdentityName(corruptDir, "valid-name"); err == nil {
		t.Fatal("corrupt node.json must fail SaveIdentityName")
	}
}

func TestLoadIdentityEnvNodeNameOverride(t *testing.T) {
	t.Setenv(EnvNodeName, "")
	if EnvNodeNameLocked() {
		t.Fatal("EnvNodeNameLocked should be false when env var is empty")
	}

	dir := t.TempDir()
	saved, err := SaveIdentityName(dir, "disk-name")
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv(EnvNodeName, "  env-node  ")
	if !EnvNodeNameLocked() {
		t.Fatal("EnvNodeNameLocked should be true when env var is set")
	}
	id, err := LoadIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	if id.NodeID != saved.NodeID || id.Name != "env-node" {
		t.Fatalf("LoadIdentity with env = %+v, want NodeID=%q Name=%q", id, saved.NodeID, "env-node")
	}
	// Disk file must remain untouched.
	raw, err := os.ReadFile(filepath.Join(dir, NodeFile))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"disk-name"`) || strings.Contains(string(raw), `"env-node"`) {
		t.Fatalf("env override clobbered node.json: %s", raw)
	}

	// Control characters and excess length in env var are sanitized cleanly.
	t.Setenv(EnvNodeName, "prefix\n"+strings.Repeat("z", MaxNodeNameLen+10))
	sanitized, err := LoadIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(sanitized.Name) != MaxNodeNameLen || strings.ContainsRune(sanitized.Name, '\n') {
		t.Fatalf("sanitized env name = %q (len=%d)", sanitized.Name, len(sanitized.Name))
	}

	// Fresh directory with env override does not write the override name to node.json.
	freshDir := t.TempDir()
	t.Setenv(EnvNodeName, "ephemeral-env")
	fresh, err := LoadIdentity(freshDir)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Name != "ephemeral-env" || len(fresh.NodeID) != 32 {
		t.Fatalf("fresh LoadIdentity with env = %+v", fresh)
	}
	freshRaw, err := os.ReadFile(filepath.Join(freshDir, NodeFile))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(freshRaw), "ephemeral-env") {
		t.Fatalf("env override should not be persisted on first run: %s", freshRaw)
	}
}

func TestSoloSetName(t *testing.T) {
	s := NewSolo(Local{Identity: Identity{NodeID: "solo-1", Name: "initial"}}, nil)
	if got := s.Self().Name; got != "initial" {
		t.Fatalf("initial Self().Name = %q, want initial", got)
	}
	s.SetName("renamed")
	if self := s.Self(); self.ID != "solo-1" || self.Name != "renamed" {
		t.Fatalf("after SetName Self() = %+v", self)
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			s.SetName("concurrent-name")
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			_ = s.Self().Name
		}
	}()
	wg.Wait()
}

func TestPostgresRemoveOfflineNodeAndSetName(t *testing.T) {
	node := pgCluster(t)
	ctx := context.Background()

	a := node("alpha", nil)
	b := node("beta", nil)

	// Self and empty ID are rejected as live.
	if err := a.RemoveOfflineNode(ctx, a.Self().ID); !errors.Is(err, ErrNodeStillLive) {
		t.Fatalf("RemoveOfflineNode(self) = %v, want ErrNodeStillLive", err)
	}
	if err := a.RemoveOfflineNode(ctx, ""); !errors.Is(err, ErrNodeStillLive) {
		t.Fatalf("RemoveOfflineNode(empty) = %v, want ErrNodeStillLive", err)
	}

	// Live peer cannot be removed.
	if err := a.RemoveOfflineNode(ctx, b.Self().ID); !errors.Is(err, ErrNodeStillLive) {
		t.Fatalf("RemoveOfflineNode(live peer) = %v, want ErrNodeStillLive", err)
	}

	// Missing node returns ErrNodeNotFound.
	if err := a.RemoveOfflineNode(ctx, "missing-node-id"); !errors.Is(err, ErrNodeNotFound) {
		t.Fatalf("RemoveOfflineNode(missing) = %v, want ErrNodeNotFound", err)
	}

	// SetName updates local Self and publishes to cluster_nodes via heartbeat.
	a.SetName("alpha-renamed")
	if got := a.Self().Name; got != "alpha-renamed" {
		t.Fatalf("Self().Name after SetName = %q, want alpha-renamed", got)
	}
	waitFor(t, "renamed node heartbeat", 3*time.Second, func() bool {
		nodes, err := a.AllNodes(ctx)
		if err != nil {
			return false
		}
		for _, n := range nodes {
			if n.ID == a.Self().ID && n.Name == "alpha-renamed" {
				return true
			}
		}
		return false
	})

	// Stop b without deleting its row, then age its last_seen past LiveAfter.
	bID := b.Self().ID
	b.halt()
	if _, err := a.db.ExecContext(ctx,
		`UPDATE cluster_nodes SET last_seen = last_seen - ? WHERE id = ?`,
		(2 * a.o.LiveAfter).Milliseconds(), bID); err != nil {
		t.Fatal(err)
	}

	notified := make(chan string, 4)
	unsub := a.Subscribe(TopicMembers, func(payload []byte) {
		select {
		case notified <- string(payload):
		default:
		}
	})
	defer unsub()

	if err := a.RemoveOfflineNode(ctx, bID); err != nil {
		t.Fatalf("RemoveOfflineNode(offline peer) = %v, want nil", err)
	}
	if err := a.RemoveOfflineNode(ctx, bID); !errors.Is(err, ErrNodeNotFound) {
		t.Fatalf("second RemoveOfflineNode = %v, want ErrNodeNotFound", err)
	}

	nodes, err := a.AllNodes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range nodes {
		if n.ID == bID {
			t.Fatalf("removed node %s still present in AllNodes", bID)
		}
	}

	deadline := time.After(2 * time.Second)
	for {
		select {
		case got := <-notified:
			if got == bID {
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for TopicMembers notification for removed node %s", bID)
		}
	}
}
