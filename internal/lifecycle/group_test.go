package lifecycle

import (
	"context"
	"testing"
)

// A panicking background job ends that job only; the group still drains
// and later jobs still run (#1566: a nil dereference in one plugin list
// refresh restarted the whole server).
func TestGroupStartRecoversPanickingJob(t *testing.T) {
	var g Group
	if !g.Start(func(context.Context) {
		var p *struct{ n int }
		_ = p.n
	}) {
		t.Fatal("Start refused the job")
	}
	ran := make(chan struct{})
	if !g.Start(func(context.Context) { close(ran) }) {
		t.Fatal("Start refused the second job")
	}
	<-ran
	if idle := g.Stop(); idle != nil {
		<-idle
	}
}
