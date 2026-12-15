package app

import (
	"testing"

	"github.com/braedonsaunders/ether/internal/cluster"
	"github.com/braedonsaunders/ether/internal/config"
)

func TestLiveTVPlacementNeverSelectsAnUnassignedWorker(t *testing.T) {
	worker := cluster.Node{
		ID: "placed", Live: true, ProtocolVersion: 1, InternalAddress: "https://placed",
		Caps: cluster.Caps{Roles: config.NodeRoles{config.RoleLiveTV}, LiveTVWorker: true},
	}
	backup := worker
	backup.ID = "other"
	for _, test := range []struct {
		name     string
		change   func(*cluster.Node)
		existing bool
		want     bool
	}{
		{name: "ready", want: true},
		{name: "offline", change: func(n *cluster.Node) { n.Live = false }},
		{name: "not assigned", change: func(n *cluster.Node) { n.Caps.LiveTVWorker = false }},
		{name: "without private transport", change: func(n *cluster.Node) { n.ProtocolVersion = 0 }},
		{name: "draining", change: func(n *cluster.Node) { n.Draining = true }},
		{name: "existing stream while draining", change: func(n *cluster.Node) { n.Draining = true }, existing: true, want: true},
		{name: "full server", change: func(n *cluster.Node) { n.Caps.Roles = nil }},
	} {
		t.Run(test.name, func(t *testing.T) {
			placed := worker
			if test.change != nil {
				test.change(&placed)
			}
			selected, ok := findLiveTVWorker([]cluster.Node{backup, placed}, placed.ID, test.existing)
			if ok != test.want || (ok && selected.ID != placed.ID) {
				t.Fatalf("found %q, available %t, want placed worker available %t", selected.ID, ok, test.want)
			}
		})
	}
}
