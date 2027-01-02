package bastion

import (
	"maps"
	"testing"
)

func TestOpenSessionsCountsPerPersonAndCluster(t *testing.T) {
	p := &Proxy{}
	first, second := p.BeginSession(7, 1), p.BeginSession(7, 1)
	other := p.BeginSession(8, 1)
	defer other()
	if got, _ := p.OpenSessions(t.Context(), 7); !maps.Equal(got, map[uint]int{1: 2}) {
		t.Fatalf("open = %v, want two on cluster 1", got)
	}
	first()
	second()
	if got, _ := p.OpenSessions(t.Context(), 7); len(got) != 0 {
		t.Fatalf("open = %v after both ended", got)
	}
}
