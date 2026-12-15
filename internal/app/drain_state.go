package app

import "github.com/braedonsaunders/ether/internal/cluster"

// drainOwner identifies an independent subsystem holding a node in drain mode.
// Multiple owners may hold drain concurrently; the node returns to rotation
// only once every active owner releases its bit.
type drainOwner uint32

const (
	drainOwnerManual drainOwner = 1 << iota
	drainOwnerUpdater
	drainOwnerCLI
	drainOwnerShutdown
)

// setDrainOwner sets or clears a single owner's drain bit and synchronizes the
// aggregate draining flag read by heartbeats and readiness probes. It returns
// the resulting aggregate draining state.
func (a *App) setDrainOwner(owner drainOwner, active bool) bool {
	if a == nil {
		return false
	}
	for {
		cur := a.drainOwners.Load()
		next := cur
		if active {
			next |= uint32(owner)
		} else {
			next &^= uint32(owner)
		}
		if a.drainOwners.CompareAndSwap(cur, next) {
			draining := next != 0
			a.draining.Store(draining)
			return draining
		}
	}
}

// activeDrainOwners returns the bitmask of all currently active drain owners.
func (a *App) activeDrainOwners() drainOwner {
	if a == nil {
		return 0
	}
	return drainOwner(a.drainOwners.Load())
}

// hasOtherDrainOwner reports whether any drain owner bit other than except is set.
func (a *App) hasOtherDrainOwner(except drainOwner) bool {
	return a.activeDrainOwners()&^except != 0
}

// applyDrainState propagates the effective draining flag to playback admission,
// cluster drain events, and the cluster heartbeat.
func (a *App) applyDrainState(reason string) {
	if a == nil {
		return
	}
	draining := a.draining.Load()
	if draining {
		a.emitClusterNodeDraining(reason)
	} else {
		a.resetClusterDrainingFlag()
	}
	if remote, ok := a.brokerPlayback.(interface{ SetDraining(bool) }); ok {
		remote.SetDraining(draining)
	}
	if a.playback != nil {
		a.playback.SetDraining(draining)
	}
	if pg, ok := a.cluster.(*cluster.Postgres); ok {
		pg.Beat()
	}
}

func (a *App) drainConflictMessage(updaterDraining bool) string {
	owners := a.activeDrainOwners()
	switch {
	case updaterDraining || owners&drainOwnerUpdater != 0:
		return "A rolling update controls this node's maintenance state."
	case owners&drainOwnerShutdown != 0:
		return "This node is draining for shutdown."
	case owners&drainOwnerCLI != 0:
		return "A CLI drain operation controls this node's maintenance state."
	default:
		return "Another operation controls this node's maintenance state."
	}
}
