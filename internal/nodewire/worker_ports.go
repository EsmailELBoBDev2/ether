package nodewire

import (
	"sync"
	"time"
)

// WorkerPorts is the calling server's view of its peers. Reports received
// about our own port cannot answer whether we can reach somebody else's.
type WorkerPorts struct {
	mu    sync.Mutex
	peers map[string]portCheck
}
type portCheck struct {
	boot, address string
	at            time.Time
	answered      bool
}

// Probed records a background check. An older check finishing after a
// failed admission must not put a failed endpoint straight back into use.
func (p *WorkerPorts) Probed(node, boot, address string, started time.Time, answered bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.peers == nil {
		p.peers = make(map[string]portCheck)
	}
	if !p.peers[node].at.After(started) {
		p.peers[node] = portCheck{boot, address, started, answered}
	}
}
func (p *WorkerPorts) Failed(node, boot, address string) {
	p.Probed(node, boot, address, time.Now(), false)
}
func (p *WorkerPorts) Ready(node, boot, address string) bool {
	p.mu.Lock()
	check := p.peers[node]
	p.mu.Unlock()
	return check.answered && check.boot == boot && check.address == address && time.Since(check.at) < 2*time.Minute
}

// Existing sessions have exactly one owner. Permit a call to an unknown
// owner, including after restart or expiry of a successful probe. A failed
// endpoint still has to pass a new background check.
func (p *WorkerPorts) CanContact(node, boot, address string) bool {
	p.mu.Lock()
	check, ok := p.peers[node]
	p.mu.Unlock()
	return !ok || check.boot != boot || check.address != address || check.answered
}
