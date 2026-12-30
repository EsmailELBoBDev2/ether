package app

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/cluster"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/livetv/dvr"
)

func (a *App) recordingPeersEnabled() bool {
	return a != nil && a.privateProtocol() != 0 && a.deployment.getGuard() != nil && a.autoLiveRelay()
}

// The writer ID survives restarts. A parallel check by ID also finds older
// recordings and volumes that moved to another server. Never send a path.
func (a *App) recordingPeer(ctx context.Context, rec dvr.Recording, remove, owner bool) (cluster.Node, error) {
	read, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	nodes, err := a.cluster.AllNodes(read)
	if err != nil {
		return cluster.Node{}, err
	}
	type result struct {
		node   cluster.Node
		status int
	}
	answers := make(chan result, len(nodes))
	writer := rec.Writer
	known := false
	missing := false
	waiting := 0
	for _, n := range nodes {
		if n.ID == rec.Writer {
			known = true
			if name := strings.TrimSpace(n.Name); name != "" {
				writer = name
			}
		}
		if n.ID == a.clusterNodeID() || !n.Caps.Roles.FullServer() {
			continue
		}
		if !liveRelayMember(n) {
			if writer == "" {
				writer = n.ID
			}
			continue
		}
		waiting++
		go func() {
			answers <- result{n, a.checkRecording(read, n, rec.ID, remove)}
		}()
	}
	for range waiting {
		answer := <-answers
		switch answer.status {
		case http.StatusOK:
			return answer.node, nil
		case http.StatusNotFound:
			if answer.node.ID == rec.Writer {
				missing = true
			}
		default:
			if writer == "" {
				writer = answer.node.ID
			}
		}
	}
	// Only the actual writer can confirm an unlink that outlived a
	// failed commit. An owner can also forget a decommissioned writer.
	if remove && owner && rec.Writer != "" {
		if !known {
			return cluster.Node{}, nil
		}
		if missing {
			for _, n := range nodes {
				if n.ID == rec.Writer {
					return n, nil
				}
			}
		}
	}
	if writer != "" {
		return cluster.Node{}, &core.RecordingNodeOfflineError{Node: writer}
	}
	return cluster.Node{}, core.ErrSourceUnavailable
}

func (a *App) checkRecording(ctx context.Context, n cluster.Node, id string, remove bool) int {
	endpoint, tr, err := a.privateTransport(ctx, a.deployment.getGuard(), n, false)
	if err != nil {
		return 0
	}
	defer tr.CloseIdleConnections()
	endpoint.Path = liveTVWorkerPath + "recording/" + id
	if remove {
		endpoint.RawQuery = "presence=1"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, endpoint.String(), nil)
	if err != nil {
		return 0
	}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		return 0
	}
	resp.Body.Close()
	return resp.StatusCode
}

func (a *App) removeRemoteRecording(ctx context.Context, rec dvr.Recording, owner bool, policy *dvr.RetentionPolicy) error {
	if !a.recordingPeersEnabled() || a.liveDVRLibrary == nil {
		return core.ErrNotAvailable
	}
	peer, err := a.recordingPeer(ctx, rec, true, owner)
	if err != nil {
		return err
	}
	if peer.ID == "" {
		err := a.liveDVRLibrary.store.RemoveHeldRecording(ctx, rec, true, nil, func() error { return nil })
		if err == nil && a.liveDVRLibrary.items != nil {
			a.liveDVRLibrary.changed()
		}
		return err
	}
	_, err = sendLiveTVWorker[bool](ctx, a, "remove-recording", liveTVWorkRequest{target: &peer, ID: rec.ID, OwnerRemoval: owner, Retention: policy})
	return err
}
