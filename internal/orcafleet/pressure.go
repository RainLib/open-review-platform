package orcafleet

// Use the hottest signal, so an idle CPU cannot mask an exhausted quota.
// Ratios are bounded before converting to percentages, including large samples.
func (s *NodeStatus) measure(n Node) {
	s.EffectiveCapacity = n.Capacity
	m := s.Metrics
	if m == nil {
		return
	}
	ratio := func(used, limit int) int {
		if limit <= 0 {
			return 0
		}
		return int(100 * float64(min(used, limit)) / float64(limit))
	}
	cpu := n.MaxCPU
	if cpu == 0 {
		cpu = 100
	}
	s.Pressure = max(ratio(m.CPU, cpu), ratio(m.RPM, n.MaxRPM), ratio(m.Threads, n.MaxThreads), ratio(m.Waiting, n.MaxWaiting), ratio(m.Tests, n.MaxTests))
	if n.Adaptive && s.Pressure >= 80 {
		// Reduce future admissions only. Never revoke a running turn.
		s.EffectiveCapacity = max(1, n.Capacity*(100-s.Pressure)/20)
	}
}

func (s NodeStatus) score(preferred string) int {
	busy := s.Active
	if s.Metrics != nil {
		busy = max(busy, s.Metrics.Active)
	}
	// A warm node can break a near tie, but cannot hide a substantially busier node.
	score := busy*10000/s.EffectiveCapacity + s.Pressure*50 + 2500*s.AccountActive/s.AccountLimit
	if s.Name == preferred {
		score -= 1000
	}
	return score
}
