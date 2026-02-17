package proxy

import (
	"sync/atomic"

	"api-gateway/internal/config"
)

// HealthChecker is the interface the balancer uses to check target health.
type HealthChecker interface {
	IsHealthy(address string) bool
}

// Target represents a single backend instance.
type Target struct {
	Address string
	Weight  int
	Scheme  string
}

// Balancer implements weighted round-robin load balancing with health awareness.
// Lock-free: uses an atomic counter for the round-robin index.
type Balancer struct {
	targets []*Target
	checker HealthChecker
	counter atomic.Int64
}

// NewBalancer creates a balancer for the given upstream targets.
func NewBalancer(targets []config.TargetConfig, checker HealthChecker) *Balancer {
	t := make([]*Target, len(targets))
	for i, tc := range targets {
		weight := tc.Weight
		if weight <= 0 {
			weight = 1
		}
		t[i] = &Target{
			Address: tc.Address,
			Weight:  weight,
			Scheme:  "http",
		}
	}
	return &Balancer{
		targets: t,
		checker: checker,
	}
}

// Next selects the next healthy target using weighted round-robin.
// Returns nil if no healthy targets are available.
func (b *Balancer) Next() *Target {
	healthy := b.healthyTargets()
	if len(healthy) == 0 {
		return nil
	}

	totalWeight := 0
	for _, t := range healthy {
		totalWeight += t.Weight
	}

	idx := int(b.counter.Add(1)-1) % totalWeight

	for _, t := range healthy {
		idx -= t.Weight
		if idx < 0 {
			return t
		}
	}

	// Should never reach here, but return first as safety net
	return healthy[0]
}

// Targets returns all configured targets.
func (b *Balancer) Targets() []*Target {
	return b.targets
}

func (b *Balancer) healthyTargets() []*Target {
	if b.checker == nil {
		return b.targets
	}
	healthy := make([]*Target, 0, len(b.targets))
	for _, t := range b.targets {
		if b.checker.IsHealthy(t.Address) {
			healthy = append(healthy, t)
		}
	}
	return healthy
}
